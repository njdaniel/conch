import {
  agentScopeRequestListV1,
  agentScopeRequestV1,
  disablePrincipalResponseV1,
  dmConversationV1,
  dmFileV1,
  dmPermissionRequestV1,
  dmPermissionResponseV1,
  dmPreferencesV1,
  dmReadStateV1,
  dmSnapshotV1,
  editDMMessageRequestV1,
  editDMMessageResponseV1,
  invitePrivateCallRequestV1,
  listChannelBansResponseV1,
  listChannelVoiceMutesResponseV1,
  listDMChangesResponseV1,
  listDMConversationsResponseV1,
  listDMMessagesResponseV1,
  listPrivateCallsResponseV1,
  listRecoveryRequestsResponseV1,
  openDMRequestV1,
  openDMResponseV1,
  permissionAuditPageV1,
  postDMMessageRequestV1,
  postDMMessageResponseV1,
  privateCallActionRequestV1,
  privateCallConflictV1,
  privateCallResponseV1,
  privateCallSessionV1,
  putRecoveryInstructionsRequestV1,
  recoveryCodeSetV1,
  recoveryCodeStatusV1,
  redeemRecoveryCodeRequestV1,
  recoveryInstructionsV1,
  requestPasswordRecoveryResponseV1,
  requestPasswordRecoveryV1,
  revokeIssuedResponseV1,
  searchDMMessagesResponseV1,
  setDMStateRequestV1,
  translateMessagesRequestV1,
  translateMessagesResponseV1,
  translationPreferencesV1,
  translationSettingsV1,
  claimMemberLinkRequestResponseV1,
  createMemberLinkRequestRequestV1,
  memberLinkRequestListV1,
  memberLinkRequestV1,
  permissionWhyResponseV1,
} from '../schema/generated';
import { reactionSummaryV1, reactionSummariesResponseV1, listReactorsResponseV1 } from '../schema/reaction';
// The operation table: every request the client makes of conchd, keyed by a
// stable id. Pure data and generated validators, with no DOM and no window, so
// that the browser transport here and the desktop main (issue #770, D2-3) read
// the same table and cannot drift: each builds its request from an entry, and
// neither accepts a URL, a header map or a method from its caller.
//
// An entry names the method and the path template, whether the call carries
// the bearer credential, the request and response validators of
// web/src/schema, whether the desktop renderer may invoke it directly, and
// which response fields are credentials that the desktop main consumes.
import {
  addChannelMemberRequestV1,
  changePasswordRequestV1,
  channelMemberV1,
  confirmTOTPRequestV1,
  convertGuestRequestV1,
  convertGuestResponseV1,
  createChannelRequestV1,
  createChannelResponseV1,
  channelDirectoryResponseV1,
  channelAuthorsResponseV1,
  joinChannelResponseV1,
  serverMembersResponseV1,
  createInterventionRequestV1,
  createInviteRequestV2,
  createInviteResponseV2,
  disableJoinersRequestV1,
  disableJoinersResponseV1,
  invitePreviewV2,
  createProblemReportRequestV1,
  createProblemReportResponseV1,
  listProblemReportsResponseV1,
  problemReportV1,
  updateProblemReportRequestV1,
  createSessionRequestV1,
  createSignInLinkResponseV1,
  createCredentialRequestV1,
  createCredentialResponseV1,
  createDeviceLinkRequestV1,
  createHookRequest,
  createPrincipalRequest,
  createPrincipalResponse,
  getAgentManifestResponseV1,
  putAgentManifestRequestV1,
  castDecisionRequestV1,
  getApprovalResponseV1,
  listApprovalsResponseV1,
  createHookResponse,
  createSignInLinkRequestV1,
  hidePrincipalResponseV1,
  invitePermissionRequestV1,
  listPrincipalsResponseV1,
  roleChangeRequestV1,
  roleChangeResponseV1,
  voicePermissionRequestV1,
  voicePermissionResponseV1,
  editMessageRequestV1,
  editMessageResponseV1,
  endGuestsRequestV1,
  endGuestsResponseV1,
  fileV1,
  health,
  interventionV1,
  inviteSettingsV1,
  inviteJoinersResponseV1,
  listInvitesResponseV2,
  permissionsDryRunResponseV1,
  permissionsResponseV1,
  principalBrakeDryRunResponseV1,
  permissionsSetupRequestV1,
  previewResponseV1,
  putPermissionsRequestV1,
  putTemporaryRoomSettingsRequestV1,
  temporaryRoomSettingsV1,
  invitePreviewRequestV1,
  invitePreviewV1,
  joinAccountRequestV1,
  joinAccountResponseV1,
  joinGuestRequestV1,
  joinGuestResponseV1,
  joinInfoV1,
  joinSettingsResponseV1,
  listActivityResponseV1,
  listChannelMembersResponseV1,
  listChannelsResponse,
  listGuestsResponseV1,
  listInterventionsResponseV1,
  listInvitesResponseV1,
  listMessageRevisionsResponseV1,
  listMessagesResponseV2,
  listNetsResponseV1,
  listChannelNoticesResponseV1,
  listOwnCredentialsResponseV1,
  listAccountNoticesResponseV1,
  listOwnSignInLinksResponseV1,
  listReadStateResponseV1,
  listOwnPushRegistrationsResponseV1,
  notificationPreferencesV1,
  putNotificationPreferencesRequestV1,
  listPendingNotificationsResponseV2,
  listBlocksResponseV1,
  voicePreferencesV1,
  channelNotificationsV1,
  listChannelNotificationsResponseV1,
  patchChannelNotificationsRequestV1,
  blockV1,
  pushConfigV1,
  pushRegistrationV1,
  createPushRegistrationRequestV1,
  listRunsResponseV1,
  loginRequestV1,
  loginResponseV1,
  markReadRequestV1,
  passwordUpdatedResponseV1,
  postMessageRequestV2,
  postMessageResponseV2,
  putChannelMemberRequestV1,
  putJoinSettingsRequestV1,
  reauthRequestV1,
  reauthResponseV1,
  redeemInviteGuestRequestV1,
  redeemInviteRequestV2,
  redeemInviteResponseV1,
  redeemSetupTokenRequestV1,
  redeemSetupTokenResponseV1,
  redeemSignInLinkRequestV1,
  redeemSignInLinkResponseV1,
  channelSettingsRequestV1,
  channelSettingsResponseV1,
  renameChannelRequestV1,
  renameChannelResponseV1,
  setChannelTopicRequestV1,
  setChannelTopicResponseV1,
  renamePrincipalRequestV1,
  renamePrincipalResponseV1,
  readStateV1,
  resetPasswordRequestV1,
  revokeAllCredentialsResponseV1,
  principalAvatarV1,
  runV1,
  searchMessagesResponseV2,
  sessionV1,
  setPasswordRequestV1,
  signInLinkPreviewRequestV1,
  signInLinkPreviewV1,
  removeTOTPRequestV1,
  removeTOTPResponseV1,
  totpEnrollmentV1,
  totpLoginRequestV1,
  typingRequestV1,
  voiceCameraV1,
  voiceCompanionRequestV1,
  voiceCompanionResponseV1,
  voiceOccupancyV1,
  voicePresenceStateV1,
  voicePresenceV2,
  voicePresenceV3,
  voiceSessionRequestV1,
  voiceSessionResponseV1,
  voiceShareRequestV2,
  voiceShareV1,
  voiceShareV3,
  voiceTransmitReportV1,
  whoAmIResponseV1,
  wsTicketV1,
} from '../schema/generated';
import { fromServer, type Validator } from '../schema/validate';

// How a call is authenticated. bearer sends the signed-in credential as the
// Authorization header; none sends no credential at all.
export type Auth = 'bearer' | 'none';

export interface Operation {
  readonly method: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';
  // The path template: {name} is replaced by the encoded parameter of that
  // name. A query is not part of the template; a call names it.
  readonly path: string;
  readonly auth: Auth;
  // The wire contract is defined, but conchd has yet to register the handler.
  readonly awaitingServer?: true;
  // The request body's validator, when the call has a JSON body with a schema
  // type; the response body's, when the answer is a document.
  readonly request?: Validator<never>;
  readonly response?: Validator<never>;
  // A 409 may carry a typed document with the current state.
  readonly conflict?: Validator<never>;
  // A secret route takes a password or a code with a working credential, and
  // answers a wrong one 401 auth_failed: that 401 does not end the sign-in.
  readonly secret?: true;
  // False when the desktop renderer must not invoke the operation itself: its
  // answer holds a credential, or a grant that only main may hold, or it ends
  // something main keeps the record of (the screen companion). Avatar
  // operations are also kept out of the generic bridge while the desktop
  // only bridges binary requests for file attachments. The browser holds its
  // credential itself.
  readonly renderer: boolean;
  // The response fields that are credentials, which the desktop main consumes
  // and never returns to the renderer. The exception is a secret made for
  // someone or something else (issue #1768: createMemberLink, createSignInLink,
  // totpEnroll, createPrincipalSignInLink, createPrincipalCredential,
  // createHook, issueRecoveryResetLink): the person has to see and copy it, so main's one bridge
  // function for the operation returns it once, in that call's result. The
  // operation stays renderer: false, so the generic request still refuses it.
  readonly credentials?: readonly string[];
  // True for a WebSocket upgrade: GET, opened with a single-use ticket.
  readonly socket?: true;
  // True for the five reads the server answers as a named member when a call
  // carries previewAs (Conch-Preview-As, docs/design/permission-preview.md §4).
  // The server refuses the header on every other route; the client refuses it
  // first (previewCall).
  readonly previewable?: true;
  // True for a read whose answer names its document with an ETag the client
  // keeps (documentTag); conditional is true for the write that replaces that
  // document and may name the one it was made from, in If-Match (ifMatchOf).
  // Every other answer's ETag stays in the transport.
  readonly tagged?: true;
  readonly conditional?: true;
}

// op builds an entry with the renderer allowed unless said otherwise.
function op(method: Operation['method'], path: string, auth: Auth, rest: Omit<Operation, 'method' | 'path' | 'auth' | 'renderer'> & { readonly renderer?: boolean } = {}): Operation {
  const { renderer = true, ...fields } = rest;
  return { method, path, auth, renderer, ...fields };
}

// The response field a credential-bearing answer holds the token in.
const token = ['token'] as const;

// check widens a validator to the table's type. A validator of T is a function
// of unknown; the table does not use T.
const check = <T>(validator: Validator<T>): Validator<never> => validator as unknown as Validator<never>;

// reply is check for what the server answers: a key the type lacks is ignored
// (issue #1534). A request stays strict: the desktop main refuses an extra key
// from the renderer.
const reply = <T>(validator: Validator<T>): Validator<never> => check(fromServer(validator));

// shareReply accepts the share claim versions that carry a quality, or
// VoiceShareV1 when the claim sent none. The version with a quality is tried
// first, because a validator strips the keys it does not declare from a value
// it passes, so V1 would pass a V2 answer and drop its quality (issue #1638).
// Without it the desktop main forwards no body, and every desktop share fails.
const shareReply: Validator<never> = check((value: unknown, path?: string) => {
  const withQuality = fromServer(voiceShareV3)(value, path);
  return withQuality.length === 0 ? withQuality : fromServer(voiceShareV1)(value, path);
});

// orDryRun accepts a write's dry-run answer (?dry_run=1, Permissions V2 B7a,
// #3250) or, failing that, its real answer, or for a write answered by its
// status alone (real undefined) nothing else. The dry run is tried first: it
// declares every key a real answer has and more, and a validator strips the
// keys it does not declare from a value it passes (see shareReply).
const orDryRun = <D, T>(dry: Validator<D>, real?: Validator<T>): Validator<never> =>
  check((value: unknown, path?: string) => {
    const asDry = fromServer(dry)(value, path);
    return asDry.length === 0 || real === undefined ? asDry : fromServer(real)(value, path);
  });

const presenceReply: Validator<never> = check((value: unknown, path?: string) => {
  const asV3 = fromServer(voicePresenceV3)(value, path);
  return asV3.length === 0 ? asV3 : fromServer(voicePresenceV2)(value, path);
});

// Both renderers use the same signaling operations. The desktop helper gets
// its media session separately, under main's person-feed selection check.
const privateCallAction = {
  request: check(privateCallActionRequestV1),
  response: reply(privateCallResponseV1),
  conflict: reply(privateCallConflictV1),
};

export const operations = {
  health: op('GET', '/healthz', 'none', { response: reply(health) }),
  whoami: op('GET', '/v1/whoami', 'bearer', { response: reply(whoAmIResponseV1) }),
  // Preview as member (issue #1007): the target's standing, read by an
  // administrator who sends the header. The four reads below it that are
  // marked previewable are the others the header may ride on.
  preview: op('GET', '/v1/preview', 'bearer', { response: reply(previewResponseV1), previewable: true }),

  // Sign-in and the credentials it gives. Every answer that holds a token is
  // kept out of the desktop renderer's hands.
  login: op('POST', '/v1/login', 'none', { request: check(loginRequestV1), response: reply(loginResponseV1), renderer: false, credentials: token }),
  loginTotp: op('POST', '/v1/login/totp', 'none', { request: check(totpLoginRequestV1), response: reply(loginResponseV1), renderer: false, credentials: token }),
  logout: op('DELETE', '/v1/credentials/current', 'bearer'),
  revokeAll: op('POST', '/v1/principals/{principal}/credentials/revoke-all', 'bearer', { response: reply(revokeAllCredentialsResponseV1) }),
  listOwnCredentials: op('GET', '/v1/credentials/mine', 'bearer', { response: reply(listOwnCredentialsResponseV1) }),
  endOwnCredential: op('DELETE', '/v1/credentials/mine/{id}', 'bearer'),
  // An operator revokes a credential or a hook issued to someone else
  // (manage_members), as the permissions console's issued_to_others list does.
  revokeCredential: op('DELETE', '/v1/credentials/{id}', 'bearer'),
  revokeHook: op('DELETE', '/v1/hooks/{id}', 'bearer'),
  reauth: op('POST', '/v1/reauth', 'bearer', { request: check(reauthRequestV1), response: reply(reauthResponseV1), secret: true, renderer: false }),
  changePassword: op('PUT', '/v1/password/mine', 'bearer', {
    request: check(changePasswordRequestV1),
    response: reply(passwordUpdatedResponseV1),
    secret: true,
    renderer: false,
    credentials: token,
  }),
  setPassword: op('POST', '/v1/password/mine', 'bearer', {
    request: check(setPasswordRequestV1),
    response: reply(passwordUpdatedResponseV1),
    secret: true,
    renderer: false,
    credentials: token,
  }),
  resetPassword: op('POST', '/v1/password/reset', 'none', { request: check(resetPasswordRequestV1), response: reply(passwordUpdatedResponseV1), renderer: false, credentials: token }),
  recoveryCodeStatus: op('GET', '/v1/password/recovery/codes', 'bearer', { response: reply(recoveryCodeStatusV1) }),
  generateRecoveryCodes: op('POST', '/v1/password/recovery/codes', 'bearer', {
    response: reply(recoveryCodeSetV1),
    renderer: false,
    credentials: ['codes'],
  }),
  redeemRecoveryCode: op('POST', '/v1/password/recovery/codes/redeem', 'none', {
    request: check(redeemRecoveryCodeRequestV1),
    response: reply(passwordUpdatedResponseV1),
    renderer: false,
    credentials: token,
  }),
  recoveryInstructions: op('GET', '/v1/password/recovery/instructions', 'none', { response: reply(recoveryInstructionsV1) }),
  requestPasswordRecovery: op('POST', '/v1/password/recovery/requests', 'none', {
    request: check(requestPasswordRecoveryV1),
    response: reply(requestPasswordRecoveryResponseV1),
  }),
  listRecoveryRequests: op('GET', '/v1/password/recovery/requests', 'bearer', { response: reply(listRecoveryRequestsResponseV1) }),
  issueRecoveryResetLink: op('POST', '/v1/password/recovery/requests/{id}/issue', 'bearer', {
    response: reply(createSignInLinkResponseV1),
    renderer: false,
    credentials: ['code'],
  }),
  dismissRecoveryRequest: op('DELETE', '/v1/password/recovery/requests/{id}', 'bearer'),
  putRecoveryInstructions: op('PUT', '/v1/password/recovery/instructions', 'bearer', { request: check(putRecoveryInstructionsRequestV1) }),
  setupRedeem: op('POST', '/v1/setup/redeem', 'none', { request: check(redeemSetupTokenRequestV1), response: reply(redeemSetupTokenResponseV1), renderer: false, credentials: token }),
  // The authenticator's seed and its otpauth URI: a second factor in the clear.
  totpEnroll: op('POST', '/v1/totp/enroll', 'bearer', { response: reply(totpEnrollmentV1), renderer: false, credentials: ['secret', 'uri'] }),
  totpConfirm: op('POST', '/v1/totp/confirm', 'bearer', { request: check(confirmTOTPRequestV1), secret: true }),
  totpRemove: op('POST', '/v1/totp/remove', 'bearer', { request: check(removeTOTPRequestV1), response: reply(removeTOTPResponseV1), secret: true }),

  // Devices.
  createSignInLink: op('POST', '/v1/sign-in-links/mine', 'bearer', {
    request: check(createDeviceLinkRequestV1),
    // The one-use link's code signs an account in on another device.
    response: reply(createSignInLinkResponseV1),
    renderer: false,
    credentials: ['code'],
  }),
  listSignInLinks: op('GET', '/v1/sign-in-links/mine', 'bearer', { response: reply(listOwnSignInLinksResponseV1) }),
  closeSignInLink: op('DELETE', '/v1/sign-in-links/mine/{id}', 'bearer'),
  // The member's own account notices (issue #2042): read and dismissed on a sign-in of their own.
  listNotices: op('GET', '/v1/notices/mine', 'bearer', { response: reply(listAccountNoticesResponseV1) }),
  dismissNotice: op('DELETE', '/v1/notices/mine/{id}', 'bearer'),
  previewSignInLink: op('POST', '/v1/sign-in-links/preview', 'none', { request: check(signInLinkPreviewRequestV1), response: reply(signInLinkPreviewV1) }),
  redeemSignInLink: op('POST', '/v1/sign-in-links/redeem', 'none', {
    request: check(redeemSignInLinkRequestV1),
    response: reply(redeemSignInLinkResponseV1),
    renderer: false,
    credentials: token,
  }),

  // Joining, invites and guests. Guests are removed for now (issue #1005):
  // the server refuses joinGuest and redeemInviteGuest (403 guests_disabled)
  // and no page calls them. They stay, renderer: false, because the desktop
  // bridge's functions joinAsGuest and redeemInviteAsGuest name them
  // (desktop/shared/bridge-names.ts, desktop/main/ipc.ts).
  joinInfo: op('GET', '/v1/join', 'none', { response: reply(joinInfoV1) }),
  joinGuest: op('POST', '/v1/join/guest', 'none', { request: check(joinGuestRequestV1), response: reply(joinGuestResponseV1), renderer: false, credentials: token }),
  joinAccount: op('POST', '/v1/join/account', 'none', { request: check(joinAccountRequestV1), response: reply(joinAccountResponseV1), renderer: false, credentials: token }),
  joinSettings: op('GET', '/v1/join/settings', 'bearer', { response: reply(joinSettingsResponseV1) }),
  putJoinSettings: op('PUT', '/v1/join/settings', 'bearer', { request: check(putJoinSettingsRequestV1), response: reply(joinSettingsResponseV1) }),
  inviteSettings: op('GET', '/v1/invites/settings', 'bearer', { response: reply(inviteSettingsV1) }),
  putInviteSettings: op('PUT', '/v1/invites/settings', 'bearer', { request: check(inviteSettingsV1), response: reply(inviteSettingsV1) }),
  listGuests: op('GET', '/v1/guests', 'bearer', { response: reply(listGuestsResponseV1) }),
  endGuests: op('POST', '/v1/guests/end', 'bearer', { request: check(endGuestsRequestV1), response: reply(endGuestsResponseV1) }),
  endVisit: op('POST', '/v1/guest/end', 'bearer'),
  convertGuest: op('POST', '/v1/guest/convert', 'bearer', {
    request: check(convertGuestRequestV1),
    response: reply(convertGuestResponseV1),
    renderer: false,
    credentials: token,
  }),
  // The invite's code grants an account, once, to whoever holds it.
  listInvites: op('GET', '/v1/invites', 'bearer', { response: reply(listInvitesResponseV1) }),
  // Member links and the permissions document (ADR-014).
  listMemberLinks: op('GET', '/v2/invites', 'bearer', { response: reply(listInvitesResponseV2) }),
  memberLinkJoiners: op('GET', '/v2/invites/{id}/joiners', 'bearer', { response: reply(inviteJoinersResponseV1) }),
  // A member link's code is in the answer of its creation, as an invite's was.
  createMemberLink: op('POST', '/v2/invites', 'bearer', { request: check(createInviteRequestV2), response: reply(createInviteResponseV2), renderer: false, credentials: ['code'] }),
  // Asking for a member link (Permissions V2 B2b): a member who may not make
  // one asks, a holder of manage_members approves in the server's link-request
  // channel, and the requester claims the link once. The claim's code is shown
  // to the requester alone, as createMemberLink's is to its maker; it is left
  // renderer: true because the desktop main has no bridge function for it yet
  // (see claimMemberLink in api.ts).
  createLinkRequest: op('POST', '/v2/invites/requests', 'bearer', { request: check(createMemberLinkRequestRequestV1), response: reply(memberLinkRequestV1) }),
  listLinkRequests: op('GET', '/v2/invites/requests', 'bearer', { response: reply(memberLinkRequestListV1) }),
  claimLinkRequest: op('POST', '/v2/invites/requests/{id}/claim', 'bearer', { response: reply(claimMemberLinkRequestResponseV1) }),
  previewMemberLink: op('POST', '/v2/invites/preview', 'none', { request: check(invitePreviewRequestV1), response: reply(invitePreviewV2) }),
  disableJoiners: op('POST', '/v1/invites/{id}/disable-joiners', 'bearer', { request: check(disableJoinersRequestV1), response: reply(disableJoinersResponseV1) }),
  getPermissions: op('GET', '/v1/permissions', 'bearer', { response: reply(permissionsResponseV1) }),
  putPermissions: op('PUT', '/v1/permissions', 'bearer', { request: check(putPermissionsRequestV1), response: orDryRun(permissionsDryRunResponseV1, permissionsResponseV1) }),
  // The permission audit view (Permissions V2 B7a-4, #3253): one page of
  // the trail and the activity counts.
  permissionAudit: op('GET', '/v1/audit/permissions', 'bearer', { response: reply(permissionAuditPageV1) }),
  // The temporary-room settings (Permissions V2 B3 and B7b, #3258).
  temporaryRoomSettings: op('GET', '/v1/temporary-rooms/settings', 'bearer', { response: reply(temporaryRoomSettingsV1) }),
  putTemporaryRoomSettings: op('PUT', '/v1/temporary-rooms/settings', 'bearer', { request: check(putTemporaryRoomSettingsRequestV1), response: reply(temporaryRoomSettingsV1) }),
  // The owner's one setup choice (Permissions V2 B1): owner only, once.
  putPermissionsSetup: op('PUT', '/v1/permissions/setup', 'bearer', { request: check(permissionsSetupRequestV1), response: reply(permissionsResponseV1) }),
  // Who can, and why (Permissions V2 B7a, issue #3251): yes or no for one
  // action, with the chain of rules behind it. Every answer is audited, so it
  // is asked only when a person asks, never on render.
  permissionWhy: op('GET', '/v1/permissions/why', 'bearer', { response: reply(permissionWhyResponseV1) }),
  closeInvite: op('DELETE', '/v1/invites/{id}', 'bearer'),
  previewInvite: op('POST', '/v1/invites/preview', 'none', { request: check(invitePreviewRequestV1), response: reply(invitePreviewV1) }),
  redeemInvite: op('POST', '/v2/invites/redeem', 'none', { request: check(redeemInviteRequestV2), response: reply(redeemInviteResponseV1), renderer: false, credentials: token }),
  redeemInviteGuest: op('POST', '/v1/invites/redeem-guest', 'none', {
    request: check(redeemInviteGuestRequestV1),
    response: reply(joinGuestResponseV1),
    renderer: false,
    credentials: token,
  }),

  // People and channels.
  // The Members section's actions on a person (ADR-014 design §10.2, issue
  // #1020). The answers that hold a link's code or a token are kept out of the
  // desktop renderer's hands, as every credential is.
  setRole: op('PUT', '/v1/principals/{id}/role', 'bearer', { request: check(roleChangeRequestV1), response: reply(roleChangeResponseV1) }),
  setVoicePermission: op('PUT', '/v1/principals/{id}/voice-permission', 'bearer', { request: check(voicePermissionRequestV1), response: orDryRun(principalBrakeDryRunResponseV1, voicePermissionResponseV1) }),
  setDmPermission: op('PUT', '/v1/principals/{id}/dm-permission', 'bearer', { request: check(dmPermissionRequestV1), response: reply(dmPermissionResponseV1) }),
  setInvitePermission: op('PUT', '/v1/principals/{id}/invite-permission', 'bearer', { request: check(invitePermissionRequestV1), response: orDryRun(principalBrakeDryRunResponseV1) }),
  hidePrincipal: op('POST', '/v1/principals/{id}/hide', 'bearer', { response: reply(hidePrincipalResponseV1) }),
  // 200 with what the person issued to others (issue #1464), or 204 from an older server.
  disablePrincipal: op('POST', '/v1/principals/{id}/disable', 'bearer', { response: reply(disablePrincipalResponseV1) }),
  // The owner's one call to end what a person issued to others (ADR-014 O13).
  revokeIssued: op('POST', '/v1/principals/{id}/issued/revoke-all', 'bearer', { response: reply(revokeIssuedResponseV1) }),
  enablePrincipal: op('POST', '/v1/principals/{id}/enable', 'bearer'),
  // Add an AI administrator (issue #1334, docs/design/ai-administrators.md
  // §4.2): the same routes as `conch admin ai-admin create`.
  createPrincipal: op('POST', '/v0/principals', 'bearer', { request: check(createPrincipalRequest), response: reply(createPrincipalResponse) }),
  getManifest: op('GET', '/v1/principals/{id}/manifest', 'bearer', { response: reply(getAgentManifestResponseV1) }),
  putManifest: op('PUT', '/v1/principals/{id}/manifest', 'bearer', { request: check(putAgentManifestRequestV1) }),
  // Agent scope re-approval (Permissions V2 B5g, issue #3151): the held
  // widenings, the caller's own or every one for a holder of manage_members,
  // and the apply of an approved one (recent auth for an operator). Read by
  // the console's Requests section (issue #3256).
  listAgentScopeRequests: op('GET', '/v1/agents/scope-requests', 'bearer', { response: reply(agentScopeRequestListV1) }),
  applyAgentScopeRequest: op('POST', '/v1/agents/scope-requests/{id}/apply', 'bearer', { response: reply(agentScopeRequestV1) }),
  // A decision on an approval, cast from an admin-action card.
  listApprovals: op('GET', '/v1/approvals', 'bearer', { response: reply(listApprovalsResponseV1) }),
  // One approval in any state, with the server's resolution once it is
  // terminal: a card's decided line is drawn from it (issue #2688).
  getApproval: op('GET', '/v1/approvals/{id}', 'bearer', { response: reply(getApprovalResponseV1) }),
  castDecision: op('POST', '/v1/approvals/{id}/decisions', 'bearer', { request: check(castDecisionRequestV1) }),
  createPrincipalSignInLink: op('POST', '/v1/principals/{id}/sign-in-links', 'bearer', {
    request: check(createSignInLinkRequestV1),
    response: reply(createSignInLinkResponseV1),
    renderer: false,
    credentials: ['code'],
  }),
  createPrincipalCredential: op('POST', '/v1/principals/{id}/credentials', 'bearer', {
    request: check(createCredentialRequestV1),
    response: reply(createCredentialResponseV1),
    renderer: false,
    credentials: token,
  }),
  createHook: op('POST', '/v1/hooks', 'bearer', { request: check(createHookRequest), response: reply(createHookResponse), renderer: false, credentials: token }),
  renamePrincipal: op('PUT', '/v1/principals/{id}/name', 'bearer', { request: check(renamePrincipalRequestV1), response: reply(renamePrincipalResponseV1) }),
  listChannels: op('GET', '/v1/channels', 'bearer', { response: reply(listChannelsResponse), previewable: true }),
  createChannel: op('POST', '/v1/channels', 'bearer', { request: check(createChannelRequestV1), response: reply(createChannelResponseV1) }),
  // The directory, self-join and leave (issues #982, #991), and the
  // community's member list (issue #983).
  channelDirectory: op('GET', '/v1/directory/channels', 'bearer', { response: reply(channelDirectoryResponseV1), previewable: true }),
  joinChannel: op('POST', '/v1/channels/{channel}/join', 'bearer', { response: reply(joinChannelResponseV1) }),
  leaveChannel: op('POST', '/v1/channels/{channel}/leave', 'bearer'),
  directoryMembers: op('GET', '/v1/directory/members', 'bearer', { response: reply(serverMembersResponseV1), previewable: true }),
  listAdminPrincipals: op('GET', '/v1/principals', 'bearer', { response: reply(listPrincipalsResponseV1) }),
  renameChannel: op('PUT', '/v1/channels/{id}/name', 'bearer', { request: check(renameChannelRequestV1), response: reply(renameChannelResponseV1) }),
  setChannelTopic: op('PUT', '/v1/channels/{id}/topic', 'bearer', { request: check(setChannelTopicRequestV1), response: reply(setChannelTopicResponseV1) }),
  channelSettings: op('PUT', '/v1/channels/{id}/settings', 'bearer', { request: check(channelSettingsRequestV1), response: reply(channelSettingsResponseV1) }),
  listMembers: op('GET', '/v1/channels/{channel}/members', 'bearer', { response: reply(listChannelMembersResponseV1), previewable: true }),
  channelAuthors: op('GET', '/v1/channels/{channel}/authors', 'bearer', { response: reply(channelAuthorsResponseV1) }),
  addMember: op('POST', '/v1/channels/{channel}/members', 'bearer', { request: check(addChannelMemberRequestV1), response: reply(channelMemberV1) }),
  putMember: op('PUT', '/v1/channels/{channel}/members/{principal}', 'bearer', { request: check(putChannelMemberRequestV1) }),
  listBans: op('GET', '/v1/channels/{channel}/bans', 'bearer', { response: reply(listChannelBansResponseV1) }),
  banMember: op('PUT', '/v1/channels/{channel}/bans/{principal}', 'bearer'),
  unbanMember: op('DELETE', '/v1/channels/{channel}/bans/{principal}', 'bearer'),
  kickVoice: op('DELETE', '/v1/channels/{channel}/voice/participants/{principal}', 'bearer'),
  // A moderator's mute for everyone in one channel's voice (issue #3609), and
  // who is muted there, paged by after/next_after.
  muteVoice: op('PUT', '/v1/channels/{channel}/voice/participants/{principal}/mute', 'bearer'),
  unmuteVoice: op('DELETE', '/v1/channels/{channel}/voice/participants/{principal}/mute', 'bearer'),
  listVoiceMutes: op('GET', '/v1/channels/{channel}/voice/mutes', 'bearer', { response: reply(listChannelVoiceMutesResponseV1) }),
  removeOwnMessage: op('DELETE', '/v2/channels/{channel}/messages/{id}/own', 'bearer'),
  removeMessage: op('DELETE', '/v2/channels/{channel}/messages/{id}', 'bearer'),
  removeMember: op('DELETE', '/v1/channels/{channel}/members/{principal}', 'bearer'),
  listNets: op('GET', '/v1/channels/{channel}/nets', 'bearer', { response: reply(listNetsResponseV1) }),
  // The channel's notices (issue #3189): server-written timeline lines such
  // as a bot joining, oldest first, paged by after/next_after. Members only.
  listChannelNotices: op('GET', '/v1/channels/{channel}/notices', 'bearer', { response: reply(listChannelNoticesResponseV1) }),

  // Messages and files.
  listMessages: op('GET', '/v2/channels/{channel}/messages', 'bearer', { response: reply(listMessagesResponseV2) }),
  postMessage: op('POST', '/v2/channels/{channel}/messages', 'bearer', { request: check(postMessageRequestV2), response: reply(postMessageResponseV2) }),
  // "X is typing…" (issue #1829). The answer is 204 alone, whoever was told.
  sendTyping: op('POST', '/v2/channels/{channel}/typing', 'bearer', { request: check(typingRequestV1) }),
  searchMessages: op('GET', '/v2/channels/{channel}/messages/search', 'bearer', { response: reply(searchMessagesResponseV2) }),
  // The author's own recent text (issue #845): the edit, and the earlier
  // versions only the author may read.
  editMessage: op('PUT', '/v2/channels/{channel}/messages/{id}/body', 'bearer', { request: check(editMessageRequestV1), response: reply(editMessageResponseV1) }),
  readReactions: op('GET', '/v2/channels/{channel}/reactions', 'bearer', { response: reply(reactionSummariesResponseV1) }),
  listReactors: op('GET', '/v2/channels/{channel}/messages/{id}/reactions/{emoji}', 'bearer', { response: reply(listReactorsResponseV1) }),
  setReaction: op('PUT', '/v2/channels/{channel}/messages/{id}/reactions/{emoji}', 'bearer', { response: reply(reactionSummaryV1) }),
  removeReaction: op('DELETE', '/v2/channels/{channel}/messages/{id}/reactions/{emoji}', 'bearer', { response: reply(reactionSummaryV1) }),
  // Background push (issue #1826): the browser's Web Push registration and the
  // server's copy of its notification policy. Members only; the server refuses
  // a guest or an agent.
  pushConfig: op('GET', '/v1/push/config', 'bearer', { response: reply(pushConfigV1) }),
  listPushRegistrations: op('GET', '/v1/push/registrations/mine', 'bearer', { response: reply(listOwnPushRegistrationsResponseV1) }),
  createPushRegistration: op('POST', '/v1/push/registrations', 'bearer', { request: check(createPushRegistrationRequestV1), response: reply(pushRegistrationV1) }),
  endPushRegistration: op('DELETE', '/v1/push/registrations/{id}', 'bearer'),
  getNotificationPreferences: op('GET', '/v1/notifications/preferences', 'bearer', { response: reply(notificationPreferencesV1) }),
  putNotificationPreferences: op('PUT', '/v1/notifications/preferences', 'bearer', { request: check(putNotificationPreferencesRequestV1), response: reply(notificationPreferencesV1) }),
  // The pending feed (issue #2240): the client reads its missed calls.
  listPendingNotificationsV2: op('GET', '/v2/notifications/pending', 'bearer', { response: reply(listPendingNotificationsResponseV2) }),
  // Direct-message contact preferences belong to the signed-in person.
  getDmPreferences: op('GET', '/v1/dms/preferences', 'bearer', { response: reply(dmPreferencesV1) }),
  putDmPreferences: op('PUT', '/v1/dms/preferences', 'bearer', { request: check(dmPreferencesV1), response: reply(dmPreferencesV1) }),
  // Personal blocks (issue #1832): the caller's own list, no other's.
  // Channel notification settings (issue #1831), apart from the preferences.
  listChannelNotifications: op('GET', '/v1/notifications/channels', 'bearer', { response: reply(listChannelNotificationsResponseV1) }),
  getChannelNotifications: op('GET', '/v1/notifications/channels/{channel}', 'bearer', { response: reply(channelNotificationsV1) }),
  patchChannelNotifications: op('PATCH', '/v1/notifications/channels/{channel}', 'bearer', { request: check(patchChannelNotificationsRequestV1), response: reply(channelNotificationsV1) }),
  clearChannelNotifications: op('DELETE', '/v1/notifications/channels/{channel}', 'bearer'),
  listBlocks: op('GET', '/v1/blocks', 'bearer', { response: reply(listBlocksResponseV1) }),
  putBlock: op('PUT', '/v1/blocks/{principal}', 'bearer', { response: reply(blockV1) }),
  deleteBlock: op('DELETE', '/v1/blocks/{principal}', 'bearer'),
  moderateReaction: op('DELETE', '/v2/channels/{channel}/messages/{id}/reactions/{emoji}/{principal}', 'bearer', { response: reply(reactionSummaryV1) }),
  removeReactor: op('DELETE', '/v2/channels/{channel}/messages/{id}/reactors/{principal}', 'bearer', { response: reply(reactionSummaryV1) }),
  messageRevisions: op('GET', '/v2/channels/{channel}/messages/{id}/revisions', 'bearer', { response: reply(listMessageRevisionsResponseV1) }),
  uploadFile: op('POST', '/v2/channels/{channel}/files', 'bearer', { response: reply(fileV1) }),
  fileMeta: op('GET', '/v2/files/{id}/meta', 'bearer', { response: reply(fileV1) }),
  fileBytes: op('GET', '/v2/files/{id}', 'bearer'),
  // Desktop avatars use dedicated bridge functions for bytes and writes.
  // The generic renderer request refuses all three operations.
  avatarBytes: op('GET', '/v1/principals/{id}/avatar', 'bearer', { renderer: false }),
  putAvatar: op('PUT', '/v1/principals/{id}/avatar', 'bearer', { response: reply(principalAvatarV1), renderer: false }),
  deleteAvatar: op('DELETE', '/v1/principals/{id}/avatar', 'bearer', { renderer: false }),
  listReadState: op('GET', '/v1/read-state', 'bearer', { response: reply(listReadStateResponseV1) }),
  markRead: op('PUT', '/v1/channels/{channel}/read-state', 'bearer', { request: check(markReadRequestV1), response: reply(readStateV1) }),

  // Local direct messages (issue #2016, ADR-017, pkg/schema/dm.go): one
  // conversation per pair of people, in an id space of its own. Every route is
  // for a person's own sign-in; the server decides each one again. A DM is
  // never reached through a channel operation, nor a channel through these.
  openDm: op('POST', '/v1/dms', 'bearer', { request: check(openDMRequestV1), response: reply(openDMResponseV1) }),
  listDms: op('GET', '/v1/dms', 'bearer', { response: reply(listDMConversationsResponseV1) }),
  dmSnapshot: op('GET', '/v1/dms/snapshot', 'bearer', { response: reply(dmSnapshotV1) }),
  getDm: op('GET', '/v1/dms/{conversation}', 'bearer', { response: reply(dmConversationV1) }),
  listDmMessages: op('GET', '/v1/dms/{conversation}/messages', 'bearer', { response: reply(listDMMessagesResponseV1) }),
  listDmChanges: op('GET', '/v1/dms/{conversation}/changes', 'bearer', { response: reply(listDMChangesResponseV1) }),
  postDmMessage: op('POST', '/v1/dms/{conversation}/messages', 'bearer', { request: check(postDMMessageRequestV1), response: reply(postDMMessageResponseV1) }),
  editDmMessage: op('PATCH', '/v1/dms/{conversation}/messages/{message}', 'bearer', { request: check(editDMMessageRequestV1), response: reply(editDMMessageResponseV1) }),
  removeDmMessage: op('DELETE', '/v1/dms/{conversation}/messages/{message}', 'bearer'),
  markDmRead: op('PUT', '/v1/dms/{conversation}/read-state', 'bearer', { request: check(markReadRequestV1), response: reply(dmReadStateV1) }),
  setDmState: op('PUT', '/v1/dms/{conversation}/state', 'bearer', { request: check(setDMStateRequestV1), response: reply(dmConversationV1) }),
  searchDmMessages: op('GET', '/v1/dms/{conversation}/search', 'bearer', { response: reply(searchDMMessagesResponseV1) }),
  uploadDmFile: op('POST', '/v1/dms/{conversation}/files', 'bearer', { response: reply(dmFileV1) }),
  dmFileMeta: op('GET', '/v1/dms/{conversation}/files/{file}', 'bearer', { response: reply(dmFileV1) }),
  dmFileBytes: op('GET', '/v1/dms/{conversation}/files/{file}/content', 'bearer'),

  // Chat translation (issue #2837, docs/design/chat-translation.md §4.5,
  // ADR-021): optional. With no provider every one of these answers 404
  // translation_unavailable, and the client draws nothing.
  translationSettings: op('GET', '/v1/translation/settings', 'bearer', { response: reply(translationSettingsV1) }),
  translationPreferences: op('GET', '/v1/translation/preferences', 'bearer', { response: reply(translationPreferencesV1) }),
  putTranslationPreferences: op('PUT', '/v1/translation/preferences', 'bearer', { request: check(translationPreferencesV1), response: reply(translationPreferencesV1) }),
  translateChannelMessages: op('POST', '/v2/channels/{channel}/translations', 'bearer', { request: check(translateMessagesRequestV1), response: reply(translateMessagesResponseV1) }),
  translateDmMessages: op('POST', '/v1/dms/{conversation}/translations', 'bearer', { request: check(translateMessagesRequestV1), response: reply(translateMessagesResponseV1) }),

  invitePrivateCall: op('POST', '/v1/dms/{conversation}/calls', 'bearer', { request: check(invitePrivateCallRequestV1), response: reply(privateCallResponseV1) }),
  listPrivateCalls: op('GET', '/v1/dms/{conversation}/calls', 'bearer', { response: reply(listPrivateCallsResponseV1) }),
  acceptPrivateCall: op('POST', '/v1/calls/{call}/accept', 'bearer', privateCallAction),
  declinePrivateCall: op('POST', '/v1/calls/{call}/decline', 'bearer', privateCallAction),
  cancelPrivateCall: op('POST', '/v1/calls/{call}/cancel', 'bearer', privateCallAction),
  hangupPrivateCall: op('POST', '/v1/calls/{call}/hangup', 'bearer', privateCallAction),
  privateCallSession: op('POST', '/v1/calls/{call}/session', 'bearer', {
    // The grant names the room and carries its token: both are credentials,
    // so the desktop renderer can never fetch a call grant through the bridge.
    response: reply(privateCallSessionV1), renderer: false, credentials: ['token', 'room'],
  }),

  // Live feeds. A ticket is a single-use credential for one socket: main asks
  // for it and opens the socket itself, so the renderer never holds one.
  wsTicket: op('POST', '/v1/ws-tickets', 'bearer', { response: reply(wsTicketV1), renderer: false, credentials: ['ticket'] }),
  messagesSocket: op('GET', '/v2/ws', 'bearer', { socket: true }),
  eventsSocket: op('GET', '/v1/events/ws', 'bearer', { socket: true }),
  // The per-person stream (issue #2040): DM frames and rings, no channel.
  personSocket: op('GET', '/v1/events/person/ws', 'bearer', { socket: true }),
  voiceSocket: op('GET', '/v1/voice/ws', 'bearer', { socket: true }),
  occupancySocket: op('GET', '/v1/voice/occupancy/ws', 'bearer', { socket: true }),

  // The browser's own session, and agent runs.
  createSession: op('POST', '/v1/sessions', 'bearer', { request: check(createSessionRequestV1), response: reply(sessionV1) }),
  endSession: op('DELETE', '/v1/sessions/{id}', 'bearer'),
  listRuns: op('GET', '/v1/runs', 'bearer', { response: reply(listRunsResponseV1) }),
  getRun: op('GET', '/v1/runs/{id}', 'bearer', { response: reply(runV1) }),
  listActivity: op('GET', '/v1/runs/{id}/activity', 'bearer', { response: reply(listActivityResponseV1) }),
  listInterventions: op('GET', '/v1/runs/{id}/interventions', 'bearer', { response: reply(listInterventionsResponseV1) }),
  createIntervention: op('POST', '/v1/runs/{id}/interventions', 'bearer', { request: check(createInterventionRequestV1), response: reply(interventionV1) }),

  // Voice. The session grant holds the join token of the person's own voice:
  // the desktop renderer never holds it (D1-2), so it cannot ask for one.
  voiceSession: op('POST', '/v1/channels/{channel}/voice/session', 'bearer', { request: check(voiceSessionRequestV1), response: reply(voiceSessionResponseV1), renderer: false, credentials: ['rooms'] }),
  // Whether a join of the person's own voice is still their current one
  // (issue #3879): the browser's alone, as the session is.
  voiceSessionCurrent: op('GET', '/v1/channels/{channel}/voice/session', 'bearer', { renderer: false }),
  voicePresence: op('GET', '/v1/channels/{channel}/voice', 'bearer', { response: presenceReply }),
  voiceTransmit: op('POST', '/v1/channels/{channel}/voice/transmit', 'bearer', { request: check(voiceTransmitReportV1) }),
  // A dedicated operation sends controls for one media connection.
  voicePresenceState: op('PUT', '/v1/channels/{channel}/voice/presence-state', 'bearer', { request: check(voicePresenceStateV1) }),
  // The signed-in person's own volumes and mutes (issue #3575). A write that
  // names the document it was made from is 412 once that has changed (#3581).
  getVoicePreferences: op('GET', '/v1/voice/preferences', 'bearer', { response: reply(voicePreferencesV1), tagged: true }),
  putVoicePreferences: op('PUT', '/v1/voice/preferences', 'bearer', { request: check(voicePreferencesV1), response: reply(voicePreferencesV1), conditional: true }),
  voiceOccupancy: op('GET', '/v1/voice/occupancy', 'bearer', { response: reply(voiceOccupancyV1) }),
  claimShare: op('POST', '/v1/channels/{channel}/voice/share', 'bearer', { request: check(voiceShareRequestV2), response: shareReply }),
  stopShare: op('DELETE', '/v1/channels/{channel}/voice/share', 'bearer'),
  // The viewer (issue #936, voice-control-plane.md §13): the second
  // participant, p<id>.view, that lets a tab watch beside the voice of
  // another client; and, on the desktop, main's screen companion,
  // p<id>.screen (issue #1579). Its answer holds a join token, so the
  // renderer never invokes it; the DELETE removes it and answers 204. The
  // desktop renderer does not invoke the DELETE either: main holds the record
  // of its companion (and the LiveKit origin it allows), and ends it itself.
  voiceViewer: op('POST', '/v1/channels/{channel}/voice/companion', 'bearer', { request: check(voiceCompanionRequestV1), response: reply(voiceCompanionResponseV1), renderer: false, credentials: token }),
  voiceViewerEnd: op('DELETE', '/v1/channels/{channel}/voice/companion', 'bearer', { renderer: false }),
  // The camera claim (ADR-015): claimed by the person's camera button, or
  // continued by naming the claim (?started_at=), and released.
  claimCamera: op('POST', '/v1/channels/{channel}/voice/camera', 'bearer', { response: reply(voiceCameraV1) }),
  stopCamera: op('DELETE', '/v1/channels/{channel}/voice/camera', 'bearer'),

  // Report a problem.
  sendReport: op('POST', '/v1/reports', 'bearer', { request: check(createProblemReportRequestV1), response: reply(createProblemReportResponseV1) }),
  // Problem reports, for operators (issue #1029): the list, one report, and
  // marking one filed.
  listReports: op('GET', '/v1/reports', 'bearer', { response: reply(listProblemReportsResponseV1) }),
  getReport: op('GET', '/v1/reports/{id}', 'bearer', { response: reply(problemReportV1) }),
  fileReport: op('PUT', '/v1/reports/{id}', 'bearer', { request: check(updateProblemReportRequestV1), response: reply(problemReportV1) }),
} as const satisfies Record<string, Operation>;

export type OperationId = keyof typeof operations;

export const isOperationServed = (id: OperationId): boolean => operations[id].awaitingServer !== true;

// The values a path template takes. Numbers are written as decimal.
export type Params = Readonly<Record<string, string | number>>;

// A call: an operation, the values of its path, and its query. query is
// already encoded and has no leading "?"; build it with queryOf, or for a
// file name with fileQuery.
export interface Call {
  readonly op: OperationId;
  readonly params?: Params;
  readonly query?: string;
  // The principal whose view this read asks for (Conch-Preview-As). Set only
  // by previewCall, on the five previewable reads; a transport sends it as the
  // header on a GET and refuses it on anything else. There is no ambient
  // setting: a call carries it or it does not.
  readonly previewAs?: number;
  // The document this write was made from (documentTag), sent as If-Match. Set
  // only by ifMatchCall, on a conditional write; a transport's send refuses it
  // on any other operation.
  readonly ifMatch?: string;
}

// The header that asks a previewable read to answer as another member.
export const previewHeader = 'Conch-Preview-As';

export function call(id: OperationId, params?: Params, query?: string): Call {
  return { op: id, ...(params === undefined ? {} : { params }), ...(query === undefined ? {} : { query }) };
}

// previewCall is a call that asks a previewable read to answer as target. An
// operation not marked previewable is a mistake in the caller, never sent.
export function previewCall(id: OperationId, target: number, params?: Params, query?: string): Call {
  if (operations[id].previewable !== true) throw new Error(`operation ${id} cannot be previewed`);
  return { ...call(id, params, query), previewAs: target };
}

// documentTag is the ETag of a tagged read, as conchd makes it: a strong tag of
// 64 hex digits. Anything else gives undefined: an older server sends none, and
// one that a proxy changed on the way (weak, or marked with an encoding) would
// match nothing at the server. The write then goes without a condition.
export function documentTag(etag: string | null | undefined): string | undefined {
  return etag !== null && etag !== undefined && /^"[0-9a-f]{64}"$/u.test(etag) ? etag : undefined;
}

// ifMatchCall is a call of a conditional write that names the document it was
// made from; with no tag it is the call alone, and replaces what is there.
export function ifMatchCall(id: OperationId, tag: string | undefined): Call {
  if (operations[id].conditional !== true) throw new Error(`operation ${id} takes no condition`);
  return { ...call(id), ...(tag === undefined ? {} : { ifMatch: tag }) };
}

// ifMatchOf is the condition a write carries, checked: only a conditional
// operation has one. A condition is never dropped, which would make the write
// one that replaces whatever is there.
export function ifMatchOf(c: Call): string | undefined {
  if (c.ifMatch !== undefined && (operations[c.op].conditional !== true || documentTag(c.ifMatch) === undefined)) throw new TypeError(`operation ${c.op} takes no such condition`);
  return c.ifMatch;
}

// queryOf encodes a query as the platform's URLSearchParams does.
export function queryOf(values: Readonly<Record<string, string>>): string {
  return new URLSearchParams(values).toString();
}

// fileQuery is the query of an upload: the file's name, escaped as a URI
// component (a space is %20).
export function fileQuery(name: string): string {
  return `filename=${encodeURIComponent(name)}`;
}

// fileNameHeader carries an upload's file name to conchd. A name in the query
// string is written into a reverse proxy's access log with the rest of the
// request line (#2292); a header is not. conchd still reads the query, for
// clients older than this one.
export const fileNameHeader = 'X-Conch-Filename';

// fileNameHeaderValue is a file name as the header takes it: a URI component,
// so a name with any character, a space or a non-ASCII one included, travels
// as ASCII and conchd decodes it back.
export function fileNameHeaderValue(name: string): string {
  return encodeURIComponent(name);
}

// withFileNameHeader splits an upload call into the call to send, with the
// file name taken out of its query, and the header that carries the name
// instead. A call whose query names no file is returned as it is, with no
// header; the server refuses it.
export function withFileNameHeader(c: Call): { readonly call: Call; readonly headers: Readonly<Record<string, string>> } {
  const query = new URLSearchParams(c.query ?? '');
  const name = query.get('filename');
  if (name === null) return { call: c, headers: {} };
  query.delete('filename');
  const rest = query.toString();
  const sent: Call = {
    op: c.op,
    ...(c.params === undefined ? {} : { params: c.params }),
    ...(rest === '' ? {} : { query: rest }),
    ...(c.previewAs === undefined ? {} : { previewAs: c.previewAs }),
  };
  return { call: sent, headers: { [fileNameHeader]: fileNameHeaderValue(name) } };
}

// pathOf is the request target of a call: the path template with each {name}
// replaced by the encoded value, then the query. A name the call does not
// give is an error in the caller, never sent as it stands.
export function pathOf(c: Call): string {
  const template = operations[c.op].path;
  const path = template.replace(/\{(\w+)\}/g, (_, name: string) => {
    const value = c.params?.[name];
    if (value === undefined) throw new Error(`operation ${c.op} needs ${name}`);
    return encodeURIComponent(String(value));
  });
  return c.query === undefined || c.query === '' ? path : `${path}?${c.query}`;
}
