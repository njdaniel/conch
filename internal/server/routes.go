package server

import (
	"net/http"

	"github.com/njdaniel/conch/pkg/schema"
)

// routeTable lists every route the server serves with its authentication
// class. It is the single source for mux registration and the authentication
// policy: New builds the mux only from this table, and TestRouteTable fails
// when a route has no policy decision. Classes only take effect under
// AuthRequired.
func (s *Server) routeTable() []route {
	rt := func(pattern string, a access, h http.Handler) route {
		return route{pattern: pattern, access: a, handler: h}
	}
	hf := func(f http.HandlerFunc) http.Handler { return f }
	callActions := newChannelWriteLimiter(inviteLimit{"private_call_actions", privateCallActionBurst,
		privateCallActionBurst * privateCallActionRefill})
	return []route{
		rt("GET /healthz", accessExempt, hf(s.handleHealth)),
		rt("GET /get-conch", accessExempt, hf(s.handleDownloadPage)),
		rt("GET /get-conch/style.css", accessExempt, hf(handleDownloadCSS)),
		rt("GET /v0/ws", accessAuthenticated, hf(s.handleWS)),
		rt("GET /v1/ws", accessAuthenticated, hf(s.handleWSV1)),
		// Takes ?ticket= (issue #270); see tickets.go.
		{pattern: "GET /v2/ws", access: accessAuthenticated, handler: hf(s.handleWSV2), acceptsTicket: true},
		// The events socket (issue #269) takes a ticket too: it is the one a
		// browser opens.
		{pattern: "GET /v1/events/ws", access: accessAuthenticated, handler: hf(s.handleEventsWS), acceptsTicket: true},
		// The per-person events stream (issue #2040): DM frames and, later,
		// rings, scoped to the caller, with no channel. A credential the person
		// made for themselves only: requireDMCredential refuses guests, agents
		// and credentials made by someone else before the upgrade. It takes
		// a ticket, as the channel socket does.
		{pattern: "GET /v1/events/person/ws", access: accessAuthenticated, handler: hf(s.handlePersonEventsWS), acceptsTicket: true},
		rt("POST /v1/ws-tickets", accessAuthenticated, hf(s.handleCreateWSTicket)),
		rt("GET /v1/whoami", accessAuthenticated, hf(s.handleWhoAmI)),
		rt("POST /v1/dms/{conversation}/calls", accessAuthenticated, s.privateCallInviteHandler()),
		rt("GET /v1/dms/{conversation}/calls", accessAuthenticated, hf(s.handleListPrivateCalls)),
		rt("GET /v1/calls/current", accessAuthenticated, s.privateCallCurrentHandler()),
		rt("POST /v1/calls/{call}/accept", accessAuthenticated, s.privateCallAction(schema.PrivateCallEventAccept, callActions)),
		rt("POST /v1/calls/{call}/decline", accessAuthenticated, s.privateCallAction(schema.PrivateCallEventDecline, callActions)),
		rt("POST /v1/calls/{call}/cancel", accessAuthenticated, s.privateCallAction(schema.PrivateCallEventCancel, callActions)),
		rt("POST /v1/calls/{call}/hangup", accessAuthenticated, s.privateCallAction(schema.PrivateCallEventHangup, callActions)),
		rt("POST /v1/calls/{call}/session", accessAuthenticated, hf(func(w http.ResponseWriter, r *http.Request) {
			s.handlePrivateCallSession(w, r, callActions)
		})),
		// Preview as member (issue #1515): the entry read of the one request
		// header, Conch-Preview-As. It is one of the five previewable routes.
		rt("GET /v1/preview", accessAuthenticated, hf(s.handlePreview)).asPreviewable(),
		rt("POST /v0/channels", accessPermission, hf(s.handleCreateChannel)).needs(schema.PermManageChannels),
		// Member channel creation (issue #981): community members only; an
		// agent and a guest are refused before the handler runs.
		rt("POST /v1/channels", accessAuthenticated, s.humansOnlyBecause(denyAgentChannelCreate, "agents cannot create channels", s.membersOnly(hf(s.handleCreateChannelV1)))),
		rt("GET /v1/channels", accessAuthenticated, hf(s.handleListChannels)).asPreviewable(),
		// The channel directory, self-join and leave (issue #982). The
		// directory and leave are for community members: an agent and a
		// guest are refused before the handler runs. Join refuses them in
		// the handler, with its own code, before any lookup.
		rt("GET /v1/directory/channels", accessAuthenticated, s.humansOnlyBecause(denyAgentDirectory, "agents cannot list the channel directory", s.membersOnly(hf(s.handleChannelDirectory)))).asPreviewable(),
		rt("POST /v1/channels/{channel}/join", accessAuthenticated, hf(s.handleJoinChannel)),
		rt("POST /v1/channels/{channel}/leave", accessAuthenticated, s.humansOnlyBecause(denyAgentLeave, "an agent's channels are its operator's to change", s.membersOnly(hf(s.handleLeaveChannel)))),
		// Channel settings (issue #981, ADR-013 O5): visibility and the
		// default mark. manage_channels, refused before any lookup, so a
		// caller without it learns nothing of which ids exist.
		rt("PUT /v1/channels/{id}/settings", accessPermission, hf(s.handleChannelSettings)).needs(schema.PermManageChannels),
		// Renaming a channel (issues #727, #791): operators or its managers,
		// addressed by id since the name is what it changes. /name is a literal
		// no {channel} route ends in, so no two patterns meet.
		rt("PUT /v1/channels/{id}/name", accessChannelManager, hf(s.handleRenameChannel)),
		rt("PUT /v1/channels/{id}/topic", accessChannelManager, hf(s.handleSetChannelTopic)),
		rt("POST /v0/principals", accessPermission, hf(s.handleCreatePrincipal)).needs(schema.PermManageMembers),
		// Renaming (issue #441): operators rename anyone, a person themselves
		// (checked in the handler).
		rt("PUT /v1/principals/{id}/name", accessOperatorOrSelf, hf(s.handleRenamePrincipal)),
		// Avatars (issue #2596, docs/design/avatars.md §3.5): a person sets
		// their own; they, or a holder of manage_members (owner-protected),
		// remove it (checked in the handlers); anyone who may learn the name
		// fetches it. Agents are refused all three, guests the two writes.
		rt("PUT /v1/principals/{id}/avatar", accessOperatorOrSelf, s.avatarRoute(s.membersOnly(hf(s.handlePutAvatar)))),
		rt("DELETE /v1/principals/{id}/avatar", accessOperatorOrSelf, s.avatarRoute(s.membersOnly(hf(s.handleDeleteAvatar)))),
		rt("GET /v1/principals/{id}/avatar", accessAuthenticated, s.avatarRoute(hf(s.handleGetAvatar))),
		// Role and owner-mark administration (issue #790, ADR-010 §6).
		rt("PUT /v1/principals/{id}/role", accessOwner, hf(s.handleSetRole)),
		rt("POST /v0/channels/{channel}/messages", accessAuthenticated, hf(s.handlePostMessage)),
		rt("GET /v0/channels/{channel}/messages", accessAuthenticated, hf(s.handleListMessages)),
		rt("POST /v1/channels/{channel}/messages", accessAuthenticated, hf(s.handlePostMessageV1)),
		rt("GET /v1/channels/{channel}/messages", accessAuthenticated, hf(s.handleListMessagesV1)),
		// Scoped messages (issue #116). The v2 list and socket are the only
		// readers that can be given a message with an audience.
		rt("POST /v2/channels/{channel}/messages", accessAuthenticated, hf(s.handlePostMessageV2)),
		rt("GET /v2/channels/{channel}/messages", accessAuthenticated, hf(s.handleListMessagesV2)),
		rt("GET /v2/channels/{channel}/messages/search", accessAuthenticated, hf(s.handleSearchMessagesV2)),
		// Files (issue #23). The two routes that fetch are for humans only:
		// an agent is refused before the handler runs. Who may fetch a file
		// is decided by the store. The upload is for humans, and for an agent
		// that holds the grant of issue #1798 (files.upload, attach in the
		// channel and membership of it); the handler refuses any other agent
		// first, with the same 403. A guest is refused by membersOnly.
		rt("POST /v2/channels/{channel}/files", accessAuthenticated, s.membersOnly(hf(s.handleUploadFile))),
		rt("GET /v2/files/{id}/meta", accessAuthenticated, s.humansOnlyFiles(hf(s.handleGetFileMeta))),
		rt("GET /v2/files/{id}", accessAuthenticated, s.humansOnlyFiles(hf(s.handleGetFile))),
		// Members of the channel and operators (checked in the handler); anyone
		// else gets the channel-not-found response.
		rt("GET /v1/channels/{channel}/members", accessAuthenticated, hf(s.handleListChannelMembers)).asPreviewable(),
		// Who wrote what the caller may read here (design §13.5): behind the
		// member list's gate, through the message visibility.
		rt("GET /v1/channels/{channel}/authors", accessAuthenticated, hf(s.handleListChannelAuthors)),
		rt("POST /v1/channels/{channel}/members", accessChannelManager, hf(s.handleAddChannelMemberByName)),
		rt("PUT /v1/channels/{channel}/members/{principal_id}", accessChannelManager, hf(s.handlePutChannelMember)),
		rt("DELETE /v1/channels/{channel}/members/{principal_id}", accessChannelManager, hf(s.handleDeleteChannelMember)),
		// Channel entry bans (issue #851, moderation.md §6): reduce-only, the
		// same class as a membership removal. The store applies the target
		// rules under its write lock.
		rt("GET /v1/channels/{channel}/bans", accessChannelManager, hf(s.handleListChannelBans)),
		rt("PUT /v1/channels/{channel}/bans/{principal_id}", accessChannelManager, hf(s.handlePutChannelBan)),
		rt("DELETE /v1/channels/{channel}/bans/{principal_id}", accessChannelManager, hf(s.handleDeleteChannelBan)),
		// Nets (issue #115). Management is operator-only; the list is open to
		// authenticated callers and filtered to the nets they are on.
		rt("POST /v1/channels/{channel}/nets", accessPermission, hf(s.handleCreateNet)).needs(schema.PermManageChannels),
		rt("GET /v1/channels/{channel}/nets", accessAuthenticated, hf(s.handleListNets)),
		rt("DELETE /v1/channels/{channel}/nets/{net}", accessPermission, hf(s.handleArchiveNet)).needs(schema.PermManageChannels),
		rt("PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}", accessPermission, hf(s.handlePutNetMember)).needs(schema.PermManageChannels),
		rt("DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}", accessPermission, hf(s.handleDeleteNetMember)).needs(schema.PermManageChannels),
		// Voice (issue #126). Human members only; checked in the handler.
		rt("POST /v1/channels/{channel}/voice/session", accessAuthenticated, hf(s.handleVoiceSession)),
		// Transmit reports (issue #135): a client reports each press and
		// release. Human members who hold a session; checked in the handler.
		rt("POST /v1/channels/{channel}/voice/transmit", accessAuthenticated, hf(s.handleVoiceTransmit)),
		rt("PUT /v1/channels/{channel}/voice/presence-state", accessAuthenticated, hf(s.handleVoicePresenceState)),
		// Screen share (issue #443): a member who holds a session claims the
		// room's one share; the sharer or an operator (member or not) stops
		// it. Checked in the handlers; see voice_share.go.
		rt("POST /v1/channels/{channel}/voice/share", accessAuthenticated, hf(s.handleVoiceShareStart)),
		rt("DELETE /v1/channels/{channel}/voice/share", accessAuthenticated, hf(s.handleVoiceShareStop)),
		// Camera (ADR-015, issue #1241): a member who holds a session and
		// use_camera claims a camera; the person or a holder of manage_channels
		// stops it. Checked in the handlers; see voice_camera.go.
		rt("POST /v1/channels/{channel}/voice/camera", accessAuthenticated, hf(s.handleVoiceCameraStart)),
		rt("DELETE /v1/channels/{channel}/voice/camera", accessAuthenticated, hf(s.handleVoiceCameraStop)),
		// Companion and viewer participants (issue #933): the second
		// participant of a person in voice. Human members who hold voice;
		// checked in the handlers; see voice_companion.go.
		// Voice-only removal (issue #850, moderation design §4): an owner, an
		// operator or this channel's manager removes a person from the
		// channel's rooms; membership and chat access are unchanged.
		rt("DELETE /v1/channels/{channel}/voice/participants/{principal_id}", accessChannelManager, hf(s.handleVoiceParticipantRemove)),
		rt("POST /v1/channels/{channel}/voice/companion", accessAuthenticated, hf(s.handleVoiceCompanion)),
		rt("DELETE /v1/channels/{channel}/voice/companion", accessAuthenticated, hf(s.handleVoiceCompanionDelete)),
		// The companion's share audio (issue #898): the share's holder
		// consents, by scope, to their companion publishing the share's
		// sound, and withdraws it. Checked in the handlers; see
		// voice_companion_audio.go.
		rt("PUT /v1/channels/{channel}/voice/companion/audio", accessAuthenticated, hf(s.handleVoiceCompanionAudio)),
		rt("DELETE /v1/channels/{channel}/voice/companion/audio", accessAuthenticated, hf(s.handleVoiceCompanionAudioDelete)),
		// Voice presence (issue #127): the snapshot and its socket.
		rt("GET /v1/channels/{channel}/voice", accessAuthenticated, hf(s.handleVoicePresence)),
		// Takes ?ticket= (issue #442): a browser cannot set a header on a
		// socket. The credential and membership re-checks are unchanged.
		{pattern: "GET /v1/voice/ws", access: accessAuthenticated, handler: hf(s.handleVoiceWS), acceptsTicket: true},
		// Voice occupancy (issue #596): how many are in each channel's voice,
		// for the caller's own channels; people with voice only, checked in the
		// handlers (voice_occupancy.go). The socket takes ?ticket= as the
		// presence socket does, for the browser.
		rt("GET /v1/voice/occupancy", accessAuthenticated, hf(s.handleVoiceOccupancy)),
		{pattern: "GET /v1/voice/occupancy/ws", access: accessAuthenticated, handler: hf(s.handleVoiceOccupancyWS), acceptsTicket: true},
		// Personal voice preferences (issue #2630): how loud each other
		// participant plays for the caller, zero being a mute. The caller's
		// own document, for people with a full, self-made credential; see
		// voice_preferences.go.
		rt("GET /v1/voice/preferences", accessAuthenticated, s.membersOnly(hf(s.handleGetVoicePreferences))),
		rt("PUT /v1/voice/preferences", accessAuthenticated, s.membersOnly(hf(s.handlePutVoicePreferences))),
		// Sessions (issue #265). Any caller with a credential; the session
		// routes act on the caller's own sessions (by credential) and the
		// list is a membership-gated read. Checked in the handlers.
		rt("POST /v1/sessions", accessAuthenticated, hf(s.handleCreateSession)),
		rt("POST /v1/sessions/{id}/heartbeat", accessAuthenticated, hf(s.handleSessionHeartbeat)),
		rt("DELETE /v1/sessions/{id}", accessAuthenticated, hf(s.handleEndSession)),
		rt("GET /v1/sessions", accessAuthenticated, hf(s.handleListSessions)),
		// Runs (issue #266). Any caller with a credential: starting a run is
		// for agents, on a session of their own credential; reporting is for
		// the credential that owns the run's session; reads are for the
		// readers who may see the run. Checked in the handlers.
		rt("POST /v1/sessions/{id}/runs", accessAuthenticated, hf(s.handleCreateRun)),
		rt("POST /v1/runs/{id}/state", accessAuthenticated, hf(s.handleSetRunState)),
		rt("POST /v1/runs/{id}/activity", accessAuthenticated, hf(s.handleAppendRunActivity)),
		rt("GET /v1/runs/{id}", accessAuthenticated, hf(s.handleGetRun)),
		rt("GET /v1/runs", accessAuthenticated, hf(s.handleListRuns)),
		rt("GET /v1/runs/{id}/activity", accessAuthenticated, hf(s.handleListRunActivity)),
		// Interventions (issue #287). A human who can see the run asks; the
		// readers who can see the run read; the credential that owns the
		// run's session polls and answers. Checked in the handlers.
		rt("POST /v1/runs/{id}/interventions", accessAuthenticated, s.membersOnly(hf(s.handleCreateIntervention))),
		rt("GET /v1/runs/{id}/interventions", accessAuthenticated, hf(s.handleListRunInterventions)),
		rt("GET /v1/interventions/{id}", accessAuthenticated, hf(s.handleGetIntervention)),
		rt("GET /v1/sessions/{id}/interventions", accessAuthenticated, hf(s.handleListSessionInterventions)),
		rt("POST /v1/interventions/{id}/ack", accessAuthenticated, hf(s.handleAckIntervention)),
		// Read state (issue #351). People only (an agent gets 403
		// human_required, in the handler); the caller's own marks, per
		// principal. See read_state.go.
		// Reactions (issue #765, docs/design/message-reactions.md §4.1). Every
		// route is authenticated; what a caller may do is decided in the
		// handlers (reactions.go). The emoji is a percent-encoded path segment.
		// A reaction is a durable record of (message, principal, emoji), and
		// counts are derived. reactions/{emoji} and reactions/{emoji}/{principal_id}
		// differ in segment count, and reactors is a literal, so no two patterns
		// meet in the mux. The two moderation routes are reduce-only, for a
		// channel's managers and operators who can see the message.
		rt("PUT /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}", accessAuthenticated, hf(s.handlePutReaction)),
		rt("DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}", accessAuthenticated, hf(s.handleDeleteReaction)),
		rt("GET /v2/channels/{channel}/messages/{message_id}/reactions", accessAuthenticated, hf(s.handleGetReactions)),
		rt("GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}", accessAuthenticated, hf(s.handleListReactors)),
		rt("GET /v2/channels/{channel}/reactions", accessAuthenticated, hf(s.handleBatchReactions)),
		rt("DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}/{principal_id}", accessChannelManager, hf(s.handleModerateReaction)),
		rt("DELETE /v2/channels/{channel}/messages/{message_id}/reactors/{principal_id}", accessChannelManager, hf(s.handleModerateReactor)),
		// Message editing (issue #845, docs/design/message-editing.md §4, §5).
		// The author, a person, replaces the text of their own recent message,
		// and reads its earlier versions; checked in the handlers
		// (message_edit.go). body and revisions are literals no other
		// .../messages/{message_id}/ route ends in.
		rt("PUT /v2/channels/{channel}/messages/{message_id}/body", accessAuthenticated, hf(s.handleEditMessage)),
		rt("GET /v2/channels/{channel}/messages/{message_id}/revisions", accessAuthenticated, hf(s.handleListMessageRevisions)),
		// Message removal (issue #852, docs/design/moderation.md §7): an owner,
		// an operator or this channel's manager removes a message they are a
		// member of the channel to see, for its whole audience. Reduce-only.
		// The handler applies the content rules (message_removal.go).
		rt("DELETE /v2/channels/{channel}/messages/{message_id}", accessChannelManager, hf(s.handleRemoveMessage)),
		// Author removal (#1828) grants no moderation standing.
		rt("DELETE /v2/channels/{channel}/messages/{message_id}/own", accessAuthenticated, hf(s.handleRemoveOwnMessage)),
		rt("GET /v1/read-state", accessAuthenticated, hf(s.handleListReadState)),
		// Notification preferences and the pending feed (issue #1713): people
		// with a full credential only. An agent is refused in the handler
		// (human_required), a guest by membersOnly (guest_not_allowed). Not
		// previewable, not in setupScopeRoutes, not in the admin catalog.
		rt("GET /v1/notifications/preferences", accessAuthenticated, s.membersOnly(hf(s.handleGetNotificationPreferences))),
		rt("PUT /v1/notifications/preferences", accessAuthenticated, s.membersOnly(hf(s.handlePutNotificationPreferences))),
		rt("GET /v1/notifications/pending", accessAuthenticated, s.membersOnly(hf(s.handleListPendingNotifications))),
		rt("GET /v2/notifications/pending", accessAuthenticated, s.membersOnly(hf(s.handleListPendingNotificationsV2))),
		// Channel notification settings (issue #1831): the same people-only
		// rule. A channel the caller is not in is channel_not_found, checked
		// in the handlers (notifications.go).
		rt("GET /v1/notifications/channels", accessAuthenticated, s.membersOnly(hf(s.handleListChannelNotifications))),
		rt("GET /v1/notifications/channels/{channel_id}", accessAuthenticated, s.membersOnly(hf(s.handleGetChannelNotifications))),
		rt("PATCH /v1/notifications/channels/{channel_id}", accessAuthenticated, s.membersOnly(hf(s.handlePatchChannelNotifications))),
		rt("DELETE /v1/notifications/channels/{channel_id}", accessAuthenticated, s.membersOnly(hf(s.handleDeleteChannelNotifications))),
		// Local direct messages (ADR-017). Every route is in
		// selfMadeCredentialRoutes and outside preview. The server-wide switch
		// has the access and recent-auth rules of the joining settings.
		rt("POST /v1/dms", accessAuthenticated, hf(s.handleOpenDM)),
		rt("GET /v1/dms", accessAuthenticated, hf(s.handleListDMs)),
		rt("GET /v1/dms/preferences", accessAuthenticated, hf(s.handleGetDMPreferences)),
		rt("PUT /v1/dms/preferences", accessAuthenticated, hf(s.handlePutDMPreferences)),
		rt("GET /v1/dms/settings", accessOperator, hf(s.handleGetDMServerSettings)),
		rt("PUT /v1/dms/settings", accessPermission, hf(s.handlePutDMServerSettings)).needs(schema.PermChangeServerSettings),
		// Chat translation (issue #2836, ADR-021): 404 translation_unavailable
		// on every route with no provider configured.
		rt("POST /v2/channels/{channel}/translations", accessAuthenticated, hf(s.handleTranslateChannelMessages)),
		rt("GET /v1/translation/preferences", accessAuthenticated, hf(s.handleGetTranslationPreferences)),
		rt("PUT /v1/translation/preferences", accessAuthenticated, hf(s.handlePutTranslationPreferences)),
		rt("GET /v1/translation/settings", accessAuthenticated, hf(s.handleGetTranslationSettings)),
		rt("PUT /v1/translation/settings", accessPermission, hf(s.handlePutTranslationSettings)).needs(schema.PermChangeServerSettings),
		rt("GET /v1/dms/snapshot", accessAuthenticated, hf(s.handleDMSnapshot)),
		rt("GET /v1/dms/{conversation}", accessAuthenticated, hf(s.handleGetDM)),
		rt("PUT /v1/dms/{conversation}/state", accessAuthenticated, hf(s.handleSetDMState)),
		rt("GET /v1/dms/{conversation}/changes", accessAuthenticated, hf(s.handleListDMChanges)),
		rt("PUT /v1/dms/{conversation}/read-state", accessAuthenticated, hf(s.handleMarkDMRead)),
		rt("GET /v1/dms/{conversation}/messages", accessAuthenticated, hf(s.handleListDMMessages)),
		rt("POST /v1/dms/{conversation}/messages", accessAuthenticated, hf(s.handlePostDMMessage)),
		rt("PATCH /v1/dms/{conversation}/messages/{message}", accessAuthenticated, hf(s.handleEditDMMessage)),
		rt("DELETE /v1/dms/{conversation}/messages/{message}", accessAuthenticated, hf(s.handleRemoveDMMessage)),
		rt("POST /v1/dms/{conversation}/files", accessAuthenticated, hf(s.handleUploadDMFile)),
		rt("GET /v1/dms/{conversation}/files/{file}", accessAuthenticated, hf(s.handleGetDMFileMeta)),
		rt("GET /v1/dms/{conversation}/files/{file}/content", accessAuthenticated, hf(s.handleGetDMFile)),
		// Personal blocks (issue #1832, docs/design/blocks.md): the caller's
		// own list, for people with a full credential; see blocks.go.
		rt("GET /v1/blocks", accessAuthenticated, s.membersOnly(hf(s.handleListBlocks))),
		rt("PUT /v1/blocks/{principal_id}", accessAuthenticated, s.membersOnly(hf(s.handlePutBlock))),
		rt("DELETE /v1/blocks/{principal_id}", accessAuthenticated, s.membersOnly(hf(s.handleDeleteBlock))),
		// Push registrations (issue #1714): the same people-only rule, and the
		// same limiter. The config is the one route any signed-in caller may
		// read: nothing in it is secret. "mine" is a literal, so the mux never
		// hands it to {id} (which has no GET anyway). Not previewable, not in
		// setupScopeRoutes, not in the admin catalog.
		rt("GET /v1/push/config", accessAuthenticated, hf(s.handleGetPushConfig)),
		rt("POST /v1/push/registrations", accessAuthenticated, s.membersOnly(hf(s.handleCreatePushRegistration))),
		rt("GET /v1/push/registrations/mine", accessAuthenticated, s.membersOnly(hf(s.handleListOwnPushRegistrations))),
		rt("PUT /v1/push/registrations/{id}", accessAuthenticated, s.membersOnly(hf(s.handlePutPushRegistration))),
		rt("DELETE /v1/push/registrations/{id}", accessAuthenticated, s.membersOnly(hf(s.handleDeletePushRegistration))),
		rt("PUT /v1/channels/{channel}/read-state", accessAuthenticated, hf(s.handlePutReadState)),
		rt("PUT /v1/principals/{id}/manifest", accessPermission, hf(s.handlePutManifest)).needs(schema.PermManageMembers),
		// Operators, or the agent the manifest belongs to (checked in the handler).
		rt("GET /v1/principals/{id}/manifest", accessOperatorOrSelf, hf(s.handleGetManifest)),
		rt("POST /v1/principals/{id}/credentials", accessPermission, hf(s.handleCreateCredential)).needs(schema.PermActAsMembers),
		rt("GET /v1/principals/{id}/credentials", accessPermission, hf(s.handleListCredentials)).needs(schema.PermManageMembers),
		rt("POST /v1/credentials/{credential_id}/rotate", accessPermission, hf(s.handleRotateCredential)).needs(schema.PermActAsMembers),
		rt("POST /v1/credentials/{credential_id}/renew", accessPermission, hf(s.handleRenewCredential)).needs(schema.PermActAsMembers),
		rt("DELETE /v1/credentials/{credential_id}", accessPermission, hf(s.handleRevokeCredential)).needs(schema.PermManageMembers),
		// Signing out (issue #439): the caller revokes the credential the
		// request came with. More specific than the route above, so the mux
		// never hands "current" to it as an id.
		rt("DELETE /v1/credentials/current", accessAuthenticated, hf(s.handleRevokeCurrentCredential)),
		// Your sign-ins (issue #496): the caller lists its own live
		// credentials and ends any one of them by id; another's id is 404,
		// as one never issued (checked in the store). There is no GET of one
		// credential, and ending one has a segment more than the operator's
		// revoke above, so neither route meets another in the mux.
		rt("GET /v1/credentials/mine", accessAuthenticated, hf(s.handleListOwnCredentials)),
		// End visit (issue #705): a guest ends its own visit; anyone else is
		// not a guest (checked in the handler). The entry routes are #710's.
		rt("POST /v1/guest/end", accessAuthenticated, hf(s.handleEndVisit)),
		// Create an account during a visit (issue #711): the guest itself,
		// with a name and a password, over HTTPS or loopback; anyone else is
		// not a guest (checked in the handler). See conversion.go.
		rt("POST /v1/guest/convert", accessAuthenticated, hf(s.handleConvertGuest)),
		rt("DELETE /v1/credentials/mine/{id}", accessAuthenticated, hf(s.handleRevokeOwnCredential)),
		// Disabling a principal and mass revocation (issue #101).
		rt("POST /v1/principals/{id}/disable", accessPermission, hf(s.handleDisablePrincipal)).needs(schema.PermManageMembers),
		rt("POST /v1/principals/{id}/enable", accessPermission, hf(s.handleEnablePrincipal)).needs(schema.PermManageMembers),
		// Deleting an account is disabling and hiding it (issue #445): one
		// principal, or every principal from an invite or with a name
		// prefix. The list shows them all, hidden ones on request. The bulk
		// route has one segment fewer than the per-id ones, so the two never
		// meet in the mux; POST /v0/principals is another version.
		rt("POST /v1/principals/{id}/hide", accessPermission, hf(s.handleHidePrincipal)).needs(schema.PermManageMembers),
		rt("POST /v1/principals/hide", accessPermission, hf(s.handleHidePrincipals)).needs(schema.PermManageMembers),
		// The community's member list (issue #983): any member; see_member_directory
		// decides everyone versus the may-know list, manage_members the operator fields.
		rt("GET /v1/directory/members", accessAuthenticated, s.directoryRoute(hf(s.handleListDirectoryMembers))).asPreviewable(),
		rt("GET /v1/principals", accessPermission, hf(s.handleListPrincipals)).needs(schema.PermManageMembers),
		// Operators, or the principal itself: "sign out everywhere" (issue
		// #439; checked in the handler).
		rt("POST /v1/principals/{id}/credentials/revoke-all", accessOperatorOrSelf, hf(s.handleRevokeAllCredentials)),
		// The owner's one step revoking everything {id} issued to others
		// (ADR-014 O13, issue #1024): what a demotion, a disable or
		// act_as_members going listed. See disable.go.
		rt("POST /v1/principals/{id}/issued/revoke-all", accessOwner, hf(s.handleRevokeIssued)),
		// The audit export needs read_audit_log (ADR-014 design §7.2), an
		// owner's alone by default, and a recent proof from anyone but an
		// owner (reauthNonOwners): the trail names every member and every
		// private channel.
		rt("GET /v1/audit", accessPermission, hf(s.handleExportAudit)).wasOwnerRoute().needs(schema.PermReadAuditLog),
		// The permissions document (ADR-014, docs/design/admin-roles.md
		// §8.2): any operator reads it; changing it needs
		// change_server_settings, and the operator column an owner (checked in
		// the handler and the store). See permissions.go.
		rt("GET /v1/permissions", accessOperator, hf(s.handleGetPermissions)),
		// The admin door (issue #1326, ai-administrators §3.4): humans and
		// agents alike. What it may run is the catalog's, each action
		// judged by its own route's class, handler and store once
		// dispatched; its own checks are the caller's grant, the gate and
		// the one-shot run.
		rt("GET /v1/admin/actions", accessAuthenticated, s.membersOnly(hf(s.handleAdminCatalog))),
		rt("POST /v1/admin/actions", accessAuthenticated, s.membersOnly(hf(s.handleSubmitAdminAction))),
		rt("POST /v1/admin/actions/{approval_id}/run", accessAuthenticated, s.membersOnly(hf(s.handleRunAdminAction))),
		rt("PUT /v1/permissions", accessPermission, hf(s.handlePutPermissions)).needs(schema.PermChangeServerSettings),
		// The setup choice (Permissions V2 B1b, issue #2675): an owner's,
		// once, re-read with the stored choice inside the write. See
		// permissions_setup.go.
		rt("PUT /v1/permissions/setup", accessOwner, hf(s.handlePutPermissionsSetup)),
		rt("POST /v1/hooks", accessPermission, hf(s.handleCreateHook)).needs(schema.PermActAsMembers),
		rt("GET /v1/hooks", accessPermission, hf(s.handleListHooks)).needs(schema.PermManageMembers),
		rt("DELETE /v1/hooks/{id}", accessPermission, hf(s.handleRevokeHook)).needs(schema.PermManageMembers),
		// Invites (issue #437). Making, listing and closing one's own are for
		// people (an agent gets 403 human_required, in the handler). Preview
		// and redeem are exempt: whoever holds a code may ask what it grants
		// and use it. They carry the code in the body only, are rate-limited
		// per client address before any store work, and the store decides
		// everything else. See invites.go.
		// POST /v1/invites is retired for everyone: 409 invite_kind_retired,
		// before the body is read (issue #1134). A member link is made with POST /v2/invites, listed with GET
		// /v2/invites, previewed (exempt, as v1's) with POST /v2/invites/preview
		// and its joiners read by its maker or an operator with GET
		// /v2/invites/{id}/joiners. The joiners route has no membersOnly: a
		// guest there is a 404 invite_not_found, as for a ghost id.
		rt("POST /v1/invites", accessAuthenticated, s.membersOnly(hf(s.handleCreateInvite))),
		rt("POST /v2/invites", accessAuthenticated, s.membersOnly(hf(s.handleCreateMemberLink))),
		rt("GET /v2/invites", accessAuthenticated, s.membersOnly(hf(s.handleListMemberLinks))),
		rt("POST /v2/invites/preview", accessExempt, hf(s.handlePreviewMemberLink)),
		rt("GET /v2/invites/{id}/joiners", accessAuthenticated, hf(s.handleMemberLinkJoiners)),
		// Member link requests (Permissions V2 B2b, issue #2949): a member
		// who may not make member links asks for one, lists their requests
		// (a holder of manage_members lists all), and claims an approved
		// one's link, once. People who are members only; the store decides
		// everything else. See link_requests.go.
		rt("POST /v2/invites/requests", accessAuthenticated, s.membersOnly(hf(s.handleCreateLinkRequest))),
		rt("GET /v2/invites/requests", accessAuthenticated, s.membersOnly(hf(s.handleListLinkRequests))),
		rt("POST /v2/invites/requests/{id}/claim", accessAuthenticated, s.membersOnly(hf(s.handleClaimLinkRequest))),
		rt("GET /v1/invites", accessAuthenticated, hf(s.handleListInvites)),
		rt("DELETE /v1/invites/{id}", accessAuthenticated, hf(s.handleCloseInvite)),
		rt("POST /v1/invites/preview", accessExempt, hf(s.handlePreviewInvite)),
		// v2 (issue #707) makes the account with a password, taken with the
		// name, over HTTPS or loopback only. v1 makes nothing: it answers
		// 409 password_required to every request (#713, design §7.6 B1).
		rt("POST /v1/invites/redeem", accessExempt, hf(s.handleRedeemInvite)),
		// Guest entry (issue #710): the front door, Join as guest from the
		// bare address and through an invite. Exempt, limited and bounded as
		// redeem is; the store checks the policy again in the transaction
		// that starts the visit. See join.go. Create an account from the
		// bare address (issue #711) is exempt too, takes a password with the
		// name, over HTTPS or loopback only, and is limited before any
		// hashing.
		rt("GET /v1/join", accessExempt, hf(s.handleJoinInfo)),
		rt("POST /v1/join/guest", accessExempt, hf(s.handleJoinGuest)),
		rt("POST /v1/join/account", accessExempt, hf(s.handleJoinAccount)),
		rt("POST /v1/invites/redeem-guest", accessExempt, hf(s.handleRedeemInviteGuest)),
		// The joining settings (reading is for operators, changing is for
		// owners; issue #790), the guest list and ending visits: operators.
		// The bulk end has one segment fewer than the per-id one, so the two
		// never meet in the mux.
		rt("GET /v1/join/settings", accessOperator, hf(s.handleGetJoinSettings)),
		// Changing them needs change_server_settings (ADR-014 design §7.2),
		// an owner's alone by default; a member is told "owner required",
		// as before.
		rt("PUT /v1/join/settings", accessPermission, hf(s.handlePutJoinSettings)).wasOwnerRoute().needs(schema.PermChangeServerSettings),
		rt("GET /v1/guests", accessPermission, hf(s.handleListGuests)).needs(schema.PermManageMembers),
		rt("POST /v1/guests/{id}/end", accessPermission, hf(s.handleEndGuest)).needs(schema.PermManageMembers),
		rt("POST /v1/guests/end", accessPermission, hf(s.handleEndGuests)).needs(schema.PermManageMembers),
		// A conversion permit (issue #711): an operator lets one live guest
		// create an account although its origin's policy is closed. See
		// conversion.go.
		rt("POST /v1/guests/{id}/conversion-permit", accessPermission, hf(s.handleCreateConversionPermit)).needs(schema.PermManageMembers),
		rt("POST /v2/invites/redeem", accessExempt, hf(s.handleRedeemInviteV2)),
		// Password sign-in (issue #707): exempt, as the invite routes are,
		// and limited before any hashing; over HTTPS or loopback only. A
		// member's right password answers a credential, an operator's only a
		// challenge for the second factor. See login.go.
		rt("POST /v1/login", accessExempt, hf(s.handleLogin)),
		// Passwords (issue #708): a member's first password with an
		// operator's enrollment link, a change with the current one, and the
		// recent-password proof, for any authenticated person (the handler
		// refuses agents and guests); a reset with an operator's reset link,
		// exempt, as the other code routes are. All over HTTPS or loopback
		// only. See password_recovery.go.
		rt("POST /v1/password/mine", accessAuthenticated, hf(s.handleSetPassword)),
		rt("PUT /v1/password/mine", accessAuthenticated, hf(s.handleChangePassword)),
		rt("POST /v1/password/reset", accessExempt, hf(s.handleResetPassword)),
		rt("GET /v1/password/recovery/codes", accessAuthenticated, hf(s.handleRecoveryCodeStatus)),
		rt("POST /v1/password/recovery/codes", accessAuthenticated, hf(s.handleGenerateRecoveryCodes)),
		rt("POST /v1/password/recovery/codes/redeem", accessExempt, hf(s.handleRedeemRecoveryCode)),
		rt("POST /v1/password/recovery/requests", accessExempt, hf(s.handleRequestPasswordRecovery)),
		rt("GET /v1/password/recovery/instructions", accessExempt, hf(s.handleGetRecoveryInstructions)),
		rt("GET /v1/password/recovery/requests", accessPermission, hf(s.handleListRecoveryRequests)).needs(schema.PermActAsMembers),
		rt("POST /v1/password/recovery/requests/{id}/issue", accessPermission, hf(s.handleIssueRecoveryResetLink)).needs(schema.PermActAsMembers),
		rt("DELETE /v1/password/recovery/requests/{id}", accessPermission, hf(s.handleDismissRecoveryRequest)).needs(schema.PermActAsMembers),
		rt("PUT /v1/password/recovery/instructions", accessPermission, hf(s.handlePutRecoveryInstructions)).needs(schema.PermChangeServerSettings),
		rt("POST /v1/reauth", accessAuthenticated, hf(s.handleReauth)),
		// Passkeys (ADR-025, issue #3084): registration and management. The
		// store decides who may, on a standing proof; nothing here signs
		// anyone in. /.well-known/webauthn is always 404 (design §6.2).
		rt("POST /v1/passkeys/register/begin", accessAuthenticated, hf(s.handleBeginPasskeyRegistration)),
		rt("POST /v1/passkeys/register/finish", accessAuthenticated, hf(s.handleFinishPasskeyRegistration)),
		rt("GET /v1/passkeys/mine", accessAuthenticated, hf(s.handleListOwnPasskeys)),
		rt("PUT /v1/passkeys/mine/{id}", accessAuthenticated, hf(s.handleRenameOwnPasskey)),
		rt("DELETE /v1/passkeys/mine/{id}", accessAuthenticated, hf(s.handleRemoveOwnPasskey)),
		rt("GET /v1/principals/{id}/passkeys", accessPermission, hf(s.handleListPrincipalPasskeys)).needs(schema.PermActAsMembers),
		rt("DELETE /v1/passkeys/{id}", accessPermission, hf(s.handleRemovePrincipalPasskey)).needs(schema.PermActAsMembers),
		rt("GET /.well-known/webauthn", accessExempt, hf(handleWellKnownWebAuthn)),
		// Operator administration of invites (issue #438): who joined through
		// an invite, disabling them or everyone a person invited, the right to
		// invite, and the pause switch. Operators only; GET /v1/invites and
		// DELETE /v1/invites/{id} above serve operators everyone's invites.
		rt("GET /v1/invites/{id}/principals", accessPermission, hf(s.handleInviteJoiners)).needs(schema.PermManageMembers),
		rt("POST /v1/invites/{id}/disable-joiners", accessPermission, hf(s.handleDisableJoiners)).needs(schema.PermManageMembers),
		rt("POST /v1/principals/{id}/disable-invitees", accessPermission, hf(s.handleDisableInvitees)).needs(schema.PermManageMembers),
		rt("PUT /v1/principals/{id}/invite-permission", accessPermission, hf(s.handleInvitePermission)).needs(schema.PermManageMembers),
		// A person's voice switch (issue #984): immediate effect on live media.
		rt("PUT /v1/principals/{id}/voice-permission", accessPermission, hf(s.handleVoicePermission)).needs(schema.PermManageMembers),
		rt("PUT /v1/principals/{id}/dm-permission", accessPermission, hf(s.handlePutDMPermission)).needs(schema.PermManageMembers),
		rt("GET /v1/invites/settings", accessOperator, hf(s.handleGetInviteSettings)),
		rt("PUT /v1/invites/settings", accessPermission, hf(s.handlePutInviteSettings)).needs(schema.PermManageMembers),
		// Sign-in links (issue #493): an operator makes a one-time link that
		// signs a member back into the same account. Preview and redeem are
		// exempt, as an invite's are, and limited the same way. See
		// sign_in_links.go.
		rt("POST /v1/principals/{id}/sign-in-links", accessPermission, hf(s.handleCreateSignInLink)).needs(schema.PermActAsMembers),
		rt("POST /v1/sign-in-links/preview", accessExempt, hf(s.handlePreviewSignInLink)),
		rt("POST /v1/sign-in-links/redeem", accessExempt, hf(s.handleRedeemSignInLink)),
		// Closing one that leaked, without disabling its person.
		rt("DELETE /v1/sign-in-links/{id}", accessPermission, hf(s.handleCloseSignInLink)).needs(schema.PermManageMembers),
		// Problem reports (issue #446). Sending one is for people (an agent
		// gets 403 human_required, in the handler); reading and filing them
		// is for operators. conchd never sends a report anywhere.
		rt("POST /v1/reports", accessAuthenticated, hf(s.handleCreateReport)),
		rt("GET /v1/reports", accessOperator, hf(s.handleListReports)),
		rt("GET /v1/reports/{id}", accessOperator, hf(s.handleGetReport)),
		rt("PUT /v1/reports/{id}", accessOperator, hf(s.handleUpdateReport)),
		// Webhook ingest authenticates with its own URL token.
		rt("POST /v1/hooks/{token}", accessExempt, hf(s.handleIngestHook)),
		// Approval routes need a credential under AuthRequired but still trust
		// the body's identity fields; binding them to the caller is issue #92.
		// These are the human surface for approvals. Agents request and observe
		// approvals through MCP, where the manifest and membership gates apply,
		// so an agent credential is refused here (issue #79).
		rt("POST /v1/approvals", accessAuthenticated, s.humansOnly(s.membersOnly(hf(s.handleCreateApproval)))),
		rt("GET /v1/approvals", accessAuthenticated, s.humansOnly(s.membersOnly(hf(s.handleListOpenApprovals)))),
		rt("GET /v1/approvals/{id}", accessAuthenticated, s.humansOnly(s.membersOnly(hf(s.handleGetApproval)))),
		rt("POST /v1/approvals/{id}/decisions", accessAuthenticated, s.humansOnly(s.membersOnly(hf(s.handleCastDecision)))),
		// /mcp has its own bearer authentication (mcp.go) and is not wrapped.
		rt("/mcp", accessExempt, s.mcpHandler()),
		// Device links (issue #712): a member's own links that sign their
		// account in on another device, made under a recent-password proof.
		// Members only (the handler refuses agents, guests and operators);
		// redeemed by POST /v1/sign-in-links/redeem. See sign_in_links.go.
		rt("POST /v1/sign-in-links/mine", accessAuthenticated, hf(s.handleCreateDeviceLink)),
		rt("GET /v1/sign-in-links/mine", accessAuthenticated, hf(s.handleListOwnDeviceLinks)),
		rt("DELETE /v1/sign-in-links/mine/{id}", accessAuthenticated, hf(s.handleCloseOwnDeviceLink)),
		// Account notices (issue #2042): what the member is told about their
		// own account, such as a password set through a link someone else
		// made. Their own, on a sign-in of their own. See account_notices.go.
		rt("GET /v1/notices/mine", accessAuthenticated, hf(s.handleListAccountNotices)),
		rt("DELETE /v1/notices/mine/{id}", accessAuthenticated, hf(s.handleDismissAccountNotice)),
		// Operator sign-in and setup (issue #709). The second step of an
		// operator's sign-in and the setup token's redemption are exempt, as
		// the sign-in is, limited before any work and over HTTPS or loopback
		// only; the TOTP enrolment is for a setup-scoped credential, which
		// reaches nothing else (setupScopeRoutes). See operator_auth.go.
		rt("POST /v1/login/totp", accessExempt, hf(s.handleLoginTOTP)),
		rt("POST /v1/setup/redeem", accessExempt, hf(s.handleRedeemSetupToken)),
		rt("POST /v1/totp/enroll", accessAuthenticated, hf(s.handleEnrollTOTP)),
		rt("POST /v1/totp/confirm", accessAuthenticated, hf(s.handleConfirmTOTP)),
	}
}

// setupScopeRoutes are the only routes a setup-scoped credential reaches
// (design §5.3, review F6): whoami, the password enrolment, the TOTP
// enrolment and signing itself out, which is how the setup page's Skip ends
// it (ADR-011 item 2.1). The authentication middleware checks it for every
// request, so a route added later is closed to such a credential unless it
// is named here.
var setupScopeRoutes = map[string]bool{
	"GET /v1/whoami":                 true,
	"POST /v1/password/mine":         true,
	"POST /v1/totp/enroll":           true,
	"POST /v1/totp/confirm":          true,
	"DELETE /v1/credentials/current": true,
}

// setupTOTPOnlyRoutes are what a setup credential keeps once it has set its
// operator's password where password-only is allowed (ADR-011 item 2.1,
// store.RequestCredential.SetupTOTPOnly): setupScopeRoutes without the
// password enrolment. It ends on Skip (its own sign-out), on a confirmed
// enrolment, or at its expiry.
var setupTOTPOnlyRoutes = map[string]bool{
	"GET /v1/whoami":                 true,
	"POST /v1/totp/enroll":           true,
	"POST /v1/totp/confirm":          true,
	"DELETE /v1/credentials/current": true,
}

// recentAuthRoutes is the re-authentication class (design §5.3, §7.2,
// review F8): the routes on which an operator's browser session needs a
// recent proof of password and code (recentAuthGate). The class is a rule,
// not a list: every operator route that creates a principal, credential,
// link, permit or hook; grants a right or access; or removes or ends a
// person; and every route anyone may use that does one of those when an
// operator uses it. A route absent here is outside it, and
// TestRecentAuthClass holds every operator route and every authenticated
// write to a decision either way, with the reason.
var recentAuthRoutes = map[string]reauthRule{
	"POST /v0/principals":                                          reauthAlways,
	"PUT /v1/principals/{id}/role":                                 reauthAlways,
	"POST /v1/channels/{channel}/members":                          reauthOperators,
	"PUT /v1/channels/{channel}/members/{principal_id}":            reauthOperators,
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}": reauthAlways,
	"PUT /v1/principals/{id}/manifest":                             reauthAlways,
	"POST /v1/principals/{id}/credentials":                         reauthAlways,
	"POST /v1/credentials/{credential_id}/rotate":                  reauthAlways,
	"POST /v1/credentials/{credential_id}/renew":                   reauthAlways,
	"DELETE /v1/credentials/{credential_id}":                       reauthAlways,
	"POST /v1/principals/{id}/disable":                             reauthAlways,
	"POST /v1/principals/{id}/enable":                              reauthAlways,
	"POST /v1/principals/{id}/hide":                                reauthAlways,
	"POST /v1/principals/hide":                                     reauthAlways,
	"POST /v1/hooks":                                               reauthAlways,
	"POST /v1/invites/{id}/disable-joiners":                        reauthAlways,
	"POST /v1/principals/{id}/disable-invitees":                    reauthAlways,
	"PUT /v1/principals/{id}/invite-permission":                    reauthAlways,
	"PUT /v1/principals/{id}/voice-permission":                     reauthAlways,
	"PUT /v1/principals/{id}/dm-permission":                        reauthAlways,
	"PUT /v1/invites/settings":                                     reauthAlways,
	"PUT /v1/dms/settings":                                         reauthAlways,
	// The translation switches (issue #2836) are a server setting like the
	// DM switches: turning translation on sends members' text to the
	// provider.
	"PUT /v1/translation/settings":                   reauthAlways,
	"POST /v1/principals/{id}/sign-in-links":         reauthAlways,
	"POST /v1/password/recovery/requests/{id}/issue": reauthAlways,
	// Reading or removing another person's passkeys (issue #3084, ADR-025):
	// the store also asks the standing proof itself.
	"GET /v1/principals/{id}/passkeys":       reauthAlways,
	"DELETE /v1/passkeys/{id}":               reauthAlways,
	"PUT /v1/password/recovery/instructions": reauthAlways,
	// Guest entry (issue #710): opening or closing joining to guests, and
	// ending visits, one or in bulk.
	"PUT /v1/join/settings":    reauthAlways,
	"POST /v1/guests/{id}/end": reauthAlways,
	"POST /v1/guests/end":      reauthAlways,
	// A conversion permit (issue #711) creates a permit.
	"POST /v1/guests/{id}/conversion-permit": reauthAlways,
	// Signing out everywhere is anyone's for themself; an operator doing it
	// to someone else is the bulk revoke of the rule.
	"POST /v1/principals/{id}/credentials/revoke-all": reauthOnOthers,
	// Revoking everything someone issued to others is a bulk revoke of
	// other people's credentials, always someone else's (issue #1024).
	"POST /v1/principals/{id}/issued/revoke-all": reauthAlways,
	// A member link makes principals; an operator's has no allowance and may
	// never expire. A member's links are not in the class. An operator's
	// limited link (issue #2830: expiring within 30 days, at most 10 uses, no
	// landing channels, within the member allowance) needs no proof either:
	// the handler decides on the decoded body and refuses anything else.
	// POST /v1/invites makes nothing for anyone (issue #1134), so it is not
	// in the class.
	"POST /v2/invites": reauthOperatorsUnlessLimited,
	// Claiming a requested link (issue #2949) makes a link: an operator
	// who asked for one (a restricted operator without make_member_links)
	// proves themselves first, as for any link an operator makes. Asking
	// makes only an approval, and is not in the class.
	"POST /v2/invites/requests/{id}/claim": reauthOperators,
	// The permissions document grants rights (ADR-014 design §7.2).
	"PUT /v1/permissions": reauthAlways,
	// The setup choice writes every cell of the document (Permissions V2
	// B1b): an owner's browser session proves itself first.
	"PUT /v1/permissions/setup": reauthAlways,
	// The audit export names every member and private channel: a holder of
	// read_audit_log who is not an owner proves itself first; an owner, who
	// read it before ADR-014 without one, still does not.
	"GET /v1/audit": reauthNonOwners,
}
