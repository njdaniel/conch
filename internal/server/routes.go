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
		rt("GET /healthz", accessExempt, hf(s.handleHealth)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /get-conch", accessExempt, hf(s.handleDownloadPage)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /get-conch/style.css", accessExempt, hf(handleDownloadCSS)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /v0/ws", accessAuthenticated, hf(s.handleWS)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("GET /v1/ws", accessAuthenticated, hf(s.handleWSV1)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		// Takes ?ticket= (issue #270); see tickets.go.
		route{pattern: "GET /v2/ws", access: accessAuthenticated, handler: hf(s.handleWSV2), acceptsTicket: true}.policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		// The events socket (issue #269) takes a ticket too: it is the one a
		// browser opens.
		route{pattern: "GET /v1/events/ws", access: accessAuthenticated, handler: hf(s.handleEventsWS), acceptsTicket: true}.policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		// The per-person events stream (issue #2040): DM frames and, later,
		// rings, scoped to the caller, with no channel. A credential the person
		// made for themselves only: requireDMCredential refuses guests, agents
		// and credentials made by someone else before the upgrade. It takes
		// a ticket, as the channel socket does.
		route{pattern: "GET /v1/events/person/ws", access: accessAuthenticated, handler: hf(s.handlePersonEventsWS), acceptsTicket: true}.policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("POST /v1/ws-tickets", accessAuthenticated, hf(s.handleCreateWSTicket)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /v1/whoami", accessAuthenticated, hf(s.handleWhoAmI)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/dms/{conversation}/calls", accessAuthenticated, s.privateCallInviteHandler()).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/{conversation}/calls", accessAuthenticated, hf(s.handleListPrivateCalls)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/calls/current", accessAuthenticated, s.privateCallCurrentHandler()).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("POST /v1/calls/{call}/accept", accessAuthenticated, s.privateCallAction(schema.PrivateCallEventAccept, callActions)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("POST /v1/calls/{call}/decline", accessAuthenticated, s.privateCallAction(schema.PrivateCallEventDecline, callActions)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("POST /v1/calls/{call}/cancel", accessAuthenticated, s.privateCallAction(schema.PrivateCallEventCancel, callActions)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("POST /v1/calls/{call}/hangup", accessAuthenticated, s.privateCallAction(schema.PrivateCallEventHangup, callActions)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("POST /v1/calls/{call}/session", accessAuthenticated, hf(func(w http.ResponseWriter, r *http.Request) {
			s.handlePrivateCallSession(w, r, callActions)
		})).policy(agentsRefusedByDMGuard, breakGlassRefused),
		// Preview as member (issue #1515): the entry read of the one request
		// header, Conch-Preview-As. It is one of the five previewable routes.
		// Declared allowed, but it never answers an agent 200: without the
		// header it is 400 for everyone, and with it the preview step
		// refuses an agent (agents_no_preview) before the handler.
		rt("GET /v1/preview", accessAuthenticated, hf(s.handlePreview)).asPreviewable().policy(agentsAllowed, breakGlassRefused),
		rt("POST /v0/channels", accessPermission, hf(s.handleCreateChannel)).needs(schema.PermManageChannels).policy(agentsManifest, breakGlassRefused),
		// Member channel creation (issue #981): community members only; a
		// guest is refused before the handler runs. An agent creates on
		// channels.create_owned (issue #3152), its manifest deciding.
		rt("POST /v1/channels", accessAuthenticated, s.membersOnly(hf(s.handleCreateChannelV1))).policy(agentsManifest, breakGlassRefused),
		rt("GET /v1/channels", accessAuthenticated, hf(s.handleListChannels)).asPreviewable().policy(agentsAllowed, breakGlassRefused),
		// The channel directory, self-join and leave (issue #982). The
		// directory and leave are for community members: a guest is
		// refused before the handler runs, and join refuses one in the
		// handler, with its own code, before any lookup. An agent lists,
		// joins and leaves on channels.join_public (issue #3152), its
		// manifest deciding.
		rt("GET /v1/directory/channels", accessAuthenticated, s.membersOnly(hf(s.handleChannelDirectory))).asPreviewable().policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/channels/{channel}/join", accessAuthenticated, hf(s.handleJoinChannel)).policy(agentsManifest, breakGlassRefused).room(roomsRefusedJoin),
		rt("POST /v1/channels/{channel}/leave", accessAuthenticated, s.membersOnly(hf(s.handleLeaveChannel))).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Channel settings (issue #981, ADR-013 O5): visibility and the
		// default mark. manage_channels, refused before any lookup, so a
		// caller without it learns nothing of which ids exist.
		rt("PUT /v1/channels/{id}/settings", accessPermission, hf(s.handleChannelSettings)).needs(schema.PermManageChannels).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Renaming a channel (issues #727, #791): operators or its managers,
		// addressed by id since the name is what it changes. /name is a literal
		// no {channel} route ends in, so no two patterns meet.
		rt("PUT /v1/channels/{id}/name", accessChannelManager, hf(s.handleRenameChannel)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPath),
		rt("PUT /v1/channels/{id}/topic", accessChannelManager, hf(s.handleSetChannelTopic)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsRefused),
		rt("POST /v0/principals", accessPermission, hf(s.handleCreatePrincipal)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		// Renaming (issue #441): operators rename anyone, a person themselves
		// (checked in the handler).
		rt("PUT /v1/principals/{id}/name", accessOperatorOrSelf, hf(s.handleRenamePrincipal)).policy(agentsManifest, breakGlassRefused),
		// Avatars (issue #2596, docs/design/avatars.md §3.5): a person sets
		// their own; they, or a holder of manage_members (owner-protected),
		// remove it (checked in the handlers); anyone who may learn the name
		// fetches it. Agents are refused all three, guests the two writes.
		rt("PUT /v1/principals/{id}/avatar", accessOperatorOrSelf, s.avatarRoute(s.membersOnly(hf(s.handlePutAvatar)))).policy(refuseAgentsAvatar, breakGlassRefused),
		rt("DELETE /v1/principals/{id}/avatar", accessOperatorOrSelf, s.avatarRoute(s.membersOnly(hf(s.handleDeleteAvatar)))).policy(refuseAgentsAvatar, breakGlassRefused),
		rt("GET /v1/principals/{id}/avatar", accessAuthenticated, s.avatarRoute(hf(s.handleGetAvatar))).policy(refuseAgentsAvatar, breakGlassRefused),
		// Profile badges (issue #3790, docs/design/profile-badges.md §8): a
		// holder of manage_members makes them, sees them all and gives them,
		// and takes one off anyone (owner-protected); a person takes off
		// their own (checked in the handler). Badge names can be private, so
		// the list is for managers only.
		rt("GET /v1/badges", accessPermission, hf(s.handleListProfileBadges)).needs(schema.PermManageMembers).policy(refuseAgentsBadges, breakGlassRefused),
		rt("POST /v1/badges", accessPermission, hf(s.handleCreateProfileBadge)).needs(schema.PermManageMembers).policy(refuseAgentsBadges, breakGlassRefused),
		rt("PUT /v1/badges/{id}", accessPermission, hf(s.handleChangeProfileBadge)).needs(schema.PermManageMembers).policy(refuseAgentsBadges, breakGlassRefused),
		rt("DELETE /v1/badges/{id}", accessPermission, hf(s.handleDeleteProfileBadge)).needs(schema.PermManageMembers).policy(refuseAgentsBadges, breakGlassRefused),
		rt("PUT /v1/principals/{id}/badges/{badge_id}", accessPermission, hf(s.handleGiveProfileBadge)).needs(schema.PermManageMembers).policy(refuseAgentsBadges, breakGlassRefused),
		rt("DELETE /v1/principals/{id}/badges/{badge_id}", accessOperatorOrSelf, s.membersOnly(hf(s.handleRemoveProfileBadge))).policy(refuseAgentsBadges, breakGlassRefused),
		// Role and owner-mark administration (issue #790, ADR-010 §6).
		rt("PUT /v1/principals/{id}/role", accessOwner, hf(s.handleSetRole)).policy(agentsRefusedByClass, breakGlassRefused),
		// An agent's sponsor (issue #3148): only an owner moves it, and no
		// agent reads or sets one, the door's dispatch included.
		rt("PUT /v1/principals/{id}/sponsor", accessOwner, hf(s.handlePutAgentSponsor)).policy(refuseAgentsSponsor, breakGlassRefused),
		rt("POST /v0/channels/{channel}/messages", accessAuthenticated, hf(s.handlePostMessage)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("GET /v0/channels/{channel}/messages", accessAuthenticated, hf(s.handleListMessages)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("POST /v1/channels/{channel}/messages", accessAuthenticated, hf(s.handlePostMessageV1)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("GET /v1/channels/{channel}/messages", accessAuthenticated, hf(s.handleListMessagesV1)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		// Scoped messages (issue #116). The v2 list and socket are the only
		// readers that can be given a message with an audience.
		rt("POST /v2/channels/{channel}/messages", accessAuthenticated, hf(s.handlePostMessageV2)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("GET /v2/channels/{channel}/messages", accessAuthenticated, hf(s.handleListMessagesV2)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("GET /v2/channels/{channel}/messages/search", accessAuthenticated, hf(s.handleSearchMessagesV2)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		// Files (issue #23). The two routes that fetch are for humans only:
		// an agent is refused before the handler runs. Who may fetch a file
		// is decided by the store. The upload is for humans, and for an agent
		// that holds the grant of issue #1798 (files.upload, attach in the
		// channel and membership of it); the handler refuses any other agent
		// first, with the same 403. A guest is refused by membersOnly.
		rt("POST /v2/channels/{channel}/files", accessAuthenticated, s.membersOnly(hf(s.handleUploadFile))).policy(agentsManifest, breakGlassRefused).room(roomsRefused),
		rt("GET /v2/files/{id}/meta", accessAuthenticated, hf(s.handleGetFileMeta)).policy(refuseAgentsFiles, breakGlassRefused),
		rt("GET /v2/files/{id}", accessAuthenticated, hf(s.handleGetFile)).policy(refuseAgentsFiles, breakGlassRefused),
		// Members of the channel and operators (checked in the handler); anyone
		// else gets the channel-not-found response.
		rt("GET /v1/channels/{channel}/members", accessAuthenticated, hf(s.handleListChannelMembers)).asPreviewable().policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		// Who wrote what the caller may read here (design §13.5): behind the
		// member list's gate, through the message visibility.
		rt("GET /v1/channels/{channel}/authors", accessAuthenticated, hf(s.handleListChannelAuthors)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		// The channel's server-written notices (issue #3189).
		rt("GET /v1/channels/{channel}/notices", accessAuthenticated, hf(s.handleListChannelNotices)).policy(agentsManifest, breakGlassRefused).room(roomsRefused),
		rt("POST /v1/channels/{channel}/members", accessChannelManager, hf(s.handleAddChannelMemberByName)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPath),
		// An agent adds here only on channels.create_owned, only in a
		// channel it created and only an agent with its sponsor (issue
		// #3152): the class lets an agent through to the handler, which
		// takes it down that one path (handleAgentAddOwnedChannelMember).
		rt("PUT /v1/channels/{channel}/members/{principal_id}", accessChannelManager, hf(s.handlePutChannelMember)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		rt("DELETE /v1/channels/{channel}/members/{principal_id}", accessChannelManager, hf(s.handleDeleteChannelMember)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPath),
		// Channel entry bans (issue #851, moderation.md §6): reduce-only, the
		// same class as a membership removal. The store applies the target
		// rules under its write lock.
		rt("GET /v1/channels/{channel}/bans", accessChannelManager, hf(s.handleListChannelBans)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPath),
		rt("PUT /v1/channels/{channel}/bans/{principal_id}", accessChannelManager, hf(s.handlePutChannelBan)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPath),
		rt("DELETE /v1/channels/{channel}/bans/{principal_id}", accessChannelManager, hf(s.handleDeleteChannelBan)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPath),
		// Nets (issue #115). Management is operator-only; the list is open to
		// authenticated callers and filtered to the nets they are on.
		rt("POST /v1/channels/{channel}/nets", accessPermission, hf(s.handleCreateNet)).needs(schema.PermManageChannels).policy(agentsRefusedByClass, breakGlassRefused).room(roomsRefusedNets),
		rt("GET /v1/channels/{channel}/nets", accessAuthenticated, hf(s.handleListNets)).policy(agentsManifest, breakGlassRefused).room(roomsRefusedNets),
		rt("DELETE /v1/channels/{channel}/nets/{net}", accessPermission, hf(s.handleArchiveNet)).needs(schema.PermManageChannels).policy(agentsRefusedByClass, breakGlassRefused).room(roomsRefusedNets),
		rt("PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}", accessPermission, hf(s.handlePutNetMember)).needs(schema.PermManageChannels).policy(agentsRefusedByClass, breakGlassRefused).room(roomsRefusedNets),
		rt("DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}", accessPermission, hf(s.handleDeleteNetMember)).needs(schema.PermManageChannels).policy(agentsRefusedByClass, breakGlassRefused).room(roomsRefusedNets),
		// Voice (issue #126). Members who hold voice; checked in the handler.
		// An agent's manifest decides for it on every voice route below but
		// the removal of somebody else (issue #3242, agent_voice.go), and
		// while agentVoiceReady is false none is let in.
		rt("POST /v1/channels/{channel}/voice/session", accessAuthenticated, hf(s.handleVoiceSession)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Transmit reports (issue #135): a client reports each press and
		// release. Members who hold a session; checked in the handler.
		rt("POST /v1/channels/{channel}/voice/transmit", accessAuthenticated, hf(s.handleVoiceTransmit)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		rt("PUT /v1/channels/{channel}/voice/presence-state", accessAuthenticated, hf(s.handleVoicePresenceState)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Screen share (issue #443): a member who holds a session claims the
		// room's one share; the sharer or an operator (member or not) stops
		// it. Checked in the handlers; see voice_share.go.
		rt("POST /v1/channels/{channel}/voice/share", accessAuthenticated, hf(s.handleVoiceShareStart)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		rt("DELETE /v1/channels/{channel}/voice/share", accessAuthenticated, hf(s.handleVoiceShareStop)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Camera (ADR-015, issue #1241): a member who holds a session and
		// use_camera claims a camera; the person or a holder of manage_channels
		// stops it. Checked in the handlers; see voice_camera.go.
		rt("POST /v1/channels/{channel}/voice/camera", accessAuthenticated, hf(s.handleVoiceCameraStart)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		rt("DELETE /v1/channels/{channel}/voice/camera", accessAuthenticated, hf(s.handleVoiceCameraStop)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Companion and viewer participants (issue #933): the second
		// participant of somebody in voice. Members who hold voice;
		// checked in the handlers; see voice_companion.go.
		// Voice-only removal (issue #850, moderation design §4): an owner, an
		// operator or this channel's manager removes a person from the
		// channel's rooms; membership and chat access are unchanged.
		rt("DELETE /v1/channels/{channel}/voice/participants/{principal_id}", accessChannelManager, hf(s.handleVoiceParticipantRemove)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPathOrLobby),
		// The moderator's mute (issue #3607, moderation design §12): the same
		// people mute a person's microphone for everyone, lift it and list
		// who is muted. The store applies the standing under its write lock.
		rt("PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute", accessChannelManager, hf(s.handleVoiceMute)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPathOrLobby),
		rt("DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute", accessChannelManager, hf(s.handleVoiceUnmute)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPathOrLobby),
		rt("GET /v1/channels/{channel}/voice/mutes", accessChannelManager, hf(s.handleListVoiceMutes)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPathOrLobby),
		rt("POST /v1/channels/{channel}/voice/companion", accessAuthenticated, hf(s.handleVoiceCompanion)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		rt("DELETE /v1/channels/{channel}/voice/companion", accessAuthenticated, hf(s.handleVoiceCompanionDelete)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// The companion's share audio (issue #898): the share's holder
		// consents, by scope, to their companion publishing the share's
		// sound, and withdraws it. Checked in the handlers; see
		// voice_companion_audio.go.
		rt("PUT /v1/channels/{channel}/voice/companion/audio", accessAuthenticated, hf(s.handleVoiceCompanionAudio)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		rt("DELETE /v1/channels/{channel}/voice/companion/audio", accessAuthenticated, hf(s.handleVoiceCompanionAudioDelete)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Voice presence (issue #127): the snapshot and its socket.
		rt("GET /v1/channels/{channel}/voice", accessAuthenticated, hf(s.handleVoicePresence)).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Takes ?ticket= (issue #442): a browser cannot set a header on a
		// socket. The credential and membership re-checks are unchanged.
		route{pattern: "GET /v1/voice/ws", access: accessAuthenticated, handler: hf(s.handleVoiceWS), acceptsTicket: true}.policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Voice occupancy (issue #596): how many are in each channel's voice,
		// for the caller's own channels; callers with voice only, checked in the
		// handlers (voice_occupancy.go). The socket takes ?ticket= as the
		// presence socket does, for the browser.
		rt("GET /v1/voice/occupancy", accessAuthenticated, hf(s.handleVoiceOccupancy)).policy(agentsManifest, breakGlassRefused),
		route{pattern: "GET /v1/voice/occupancy/ws", access: accessAuthenticated, handler: hf(s.handleVoiceOccupancyWS), acceptsTicket: true}.policy(agentsManifest, breakGlassRefused),
		// Personal voice preferences (issue #2630): how loud each other
		// participant plays for the caller, zero being a mute. The caller's
		// own document, for people with a full, self-made credential; see
		// voice_preferences.go.
		rt("GET /v1/voice/preferences", accessAuthenticated, s.membersOnly(hf(s.handleGetVoicePreferences))).policy(agentsManifest, breakGlassRefused),
		rt("PUT /v1/voice/preferences", accessAuthenticated, s.membersOnly(hf(s.handlePutVoicePreferences))).policy(agentsManifest, breakGlassRefused),
		// Sessions (issue #265). Any caller with a credential; the session
		// routes act on the caller's own sessions (by credential) and the
		// list is a membership-gated read. Checked in the handlers.
		rt("POST /v1/sessions", accessAuthenticated, hf(s.handleCreateSession)).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/sessions/{id}/heartbeat", accessAuthenticated, hf(s.handleSessionHeartbeat)).policy(agentsManifest, breakGlassRefused),
		rt("DELETE /v1/sessions/{id}", accessAuthenticated, hf(s.handleEndSession)).policy(agentsManifest, breakGlassRefused),
		rt("GET /v1/sessions", accessAuthenticated, hf(s.handleListSessions)).policy(agentsManifest, breakGlassRefused).room(roomsRefusedQuery),
		// Runs (issue #266). Any caller with a credential: starting a run is
		// for agents, on a session of their own credential; reporting is for
		// the credential that owns the run's session; reads are for the
		// readers who may see the run. Checked in the handlers.
		rt("POST /v1/sessions/{id}/runs", accessAuthenticated, hf(s.handleCreateRun)).policy(agentsManifest, breakGlassRefused).room(roomsInRequest),
		rt("POST /v1/runs/{id}/state", accessAuthenticated, hf(s.handleSetRunState)).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/runs/{id}/activity", accessAuthenticated, hf(s.handleAppendRunActivity)).policy(agentsManifest, breakGlassRefused),
		rt("GET /v1/runs/{id}", accessAuthenticated, hf(s.handleGetRun)).policy(agentsManifest, breakGlassRefused),
		rt("GET /v1/runs", accessAuthenticated, hf(s.handleListRuns)).policy(agentsManifest, breakGlassRefused).room(roomsRefusedQuery),
		rt("GET /v1/runs/{id}/activity", accessAuthenticated, hf(s.handleListRunActivity)).policy(agentsManifest, breakGlassRefused),
		// Interventions (issue #287). A human who can see the run asks; the
		// readers who can see the run read; the credential that owns the
		// run's session polls and answers. Checked in the handlers.
		rt("POST /v1/runs/{id}/interventions", accessAuthenticated, s.membersOnly(hf(s.handleCreateIntervention))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("GET /v1/runs/{id}/interventions", accessAuthenticated, hf(s.handleListRunInterventions)).policy(agentsManifest, breakGlassRefused),
		rt("GET /v1/interventions/{id}", accessAuthenticated, hf(s.handleGetIntervention)).policy(agentsManifest, breakGlassRefused),
		rt("GET /v1/sessions/{id}/interventions", accessAuthenticated, hf(s.handleListSessionInterventions)).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/interventions/{id}/ack", accessAuthenticated, hf(s.handleAckIntervention)).policy(agentsManifest, breakGlassRefused),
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
		rt("PUT /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}", accessAuthenticated, hf(s.handlePutReaction)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}", accessAuthenticated, hf(s.handleDeleteReaction)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("GET /v2/channels/{channel}/messages/{message_id}/reactions", accessAuthenticated, hf(s.handleGetReactions)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}", accessAuthenticated, hf(s.handleListReactors)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("GET /v2/channels/{channel}/reactions", accessAuthenticated, hf(s.handleBatchReactions)).policy(agentsManifest, breakGlassRefused).room(roomsAllowed),
		rt("DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}/{principal_id}", accessChannelManager, hf(s.handleModerateReaction)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsRefused),
		rt("DELETE /v2/channels/{channel}/messages/{message_id}/reactors/{principal_id}", accessChannelManager, hf(s.handleModerateReactor)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsRefused),
		// Message editing (issue #845, docs/design/message-editing.md §4, §5).
		// The author, a person, replaces the text of their own recent message,
		// and reads its earlier versions; checked in the handlers
		// (message_edit.go). body and revisions are literals no other
		// .../messages/{message_id}/ route ends in.
		rt("PUT /v2/channels/{channel}/messages/{message_id}/body", accessAuthenticated, hf(s.handleEditMessage)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused).room(roomsAllowed),
		rt("GET /v2/channels/{channel}/messages/{message_id}/revisions", accessAuthenticated, hf(s.handleListMessageRevisions)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused).room(roomsRefused),
		// Message removal (issue #852, docs/design/moderation.md §7): an owner,
		// an operator or this channel's manager removes a message they are a
		// member of the channel to see, for its whole audience. Reduce-only.
		// The handler applies the content rules (message_removal.go).
		rt("DELETE /v2/channels/{channel}/messages/{message_id}", accessChannelManager, hf(s.handleRemoveMessage)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPath),
		// Author removal (#1828) grants no moderation standing.
		rt("DELETE /v2/channels/{channel}/messages/{message_id}/own", accessAuthenticated, hf(s.handleRemoveOwnMessage)).policy(agentsRefusedByHandler(errForbidden.Code), breakGlassRefused).room(roomsAllowed),
		rt("GET /v1/read-state", accessAuthenticated, hf(s.handleListReadState)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		// Notification preferences and the pending feed (issue #1713): people
		// with a full credential only. An agent is refused in the handler
		// (human_required), a guest by membersOnly (guest_not_allowed). Not
		// previewable, not in setupScopeRoutes, not in the admin catalog.
		rt("GET /v1/notifications/preferences", accessAuthenticated, s.membersOnly(hf(s.handleGetNotificationPreferences))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("PUT /v1/notifications/preferences", accessAuthenticated, s.membersOnly(hf(s.handlePutNotificationPreferences))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused).room(roomsInRequest),
		rt("GET /v1/notifications/pending", accessAuthenticated, s.membersOnly(hf(s.handleListPendingNotifications))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("GET /v2/notifications/pending", accessAuthenticated, s.membersOnly(hf(s.handleListPendingNotificationsV2))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		// Channel notification settings (issue #1831): the same people-only
		// rule. A channel the caller is not in is channel_not_found, checked
		// in the handlers (notifications.go).
		rt("GET /v1/notifications/channels", accessAuthenticated, s.membersOnly(hf(s.handleListChannelNotifications))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("GET /v1/notifications/channels/{channel_id}", accessAuthenticated, s.membersOnly(hf(s.handleGetChannelNotifications))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused).room(roomsRefused),
		rt("PATCH /v1/notifications/channels/{channel_id}", accessAuthenticated, s.membersOnly(hf(s.handlePatchChannelNotifications))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused).room(roomsRefused),
		rt("DELETE /v1/notifications/channels/{channel_id}", accessAuthenticated, s.membersOnly(hf(s.handleDeleteChannelNotifications))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused).room(roomsRefused),
		// Local direct messages (ADR-017). Every route is in
		// selfMadeCredentialRoutes and outside preview. The server-wide switch
		// has the access and recent-auth rules of the joining settings.
		rt("POST /v1/dms", accessAuthenticated, hf(s.handleOpenDM)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms", accessAuthenticated, hf(s.handleListDMs)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/preferences", accessAuthenticated, hf(s.handleGetDMPreferences)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("PUT /v1/dms/preferences", accessAuthenticated, hf(s.handlePutDMPreferences)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/settings", accessOperator, hf(s.handleGetDMServerSettings)).policy(agentsRefusedByClass, breakGlassRefused),
		rt("PUT /v1/dms/settings", accessPermission, hf(s.handlePutDMServerSettings)).needs(schema.PermChangeServerSettings).policy(agentsRefusedByClass, breakGlassRefused),
		// Chat translation (issue #2836, ADR-021): 404 translation_unavailable
		// on every route with no provider configured.
		rt("POST /v2/channels/{channel}/translations", accessAuthenticated, hf(s.handleTranslateChannelMessages)).policy(agentsManifest, breakGlassRefused).room(roomsRefused),
		rt("GET /v1/translation/preferences", accessAuthenticated, hf(s.handleGetTranslationPreferences)).policy(agentsAllowed, breakGlassRefused),
		rt("PUT /v1/translation/preferences", accessAuthenticated, hf(s.handlePutTranslationPreferences)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /v1/translation/settings", accessAuthenticated, hf(s.handleGetTranslationSettings)).policy(agentsAllowed, breakGlassRefused),
		rt("PUT /v1/translation/settings", accessPermission, hf(s.handlePutTranslationSettings)).needs(schema.PermChangeServerSettings).policy(agentsRefusedByClass, breakGlassRefused),
		rt("GET /v1/dms/snapshot", accessAuthenticated, hf(s.handleDMSnapshot)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/{conversation}", accessAuthenticated, hf(s.handleGetDM)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("PUT /v1/dms/{conversation}/state", accessAuthenticated, hf(s.handleSetDMState)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/{conversation}/changes", accessAuthenticated, hf(s.handleListDMChanges)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("PUT /v1/dms/{conversation}/read-state", accessAuthenticated, hf(s.handleMarkDMRead)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/{conversation}/messages", accessAuthenticated, hf(s.handleListDMMessages)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/{conversation}/search", accessAuthenticated, hf(s.handleSearchDMMessages)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("POST /v1/dms/{conversation}/messages", accessAuthenticated, hf(s.handlePostDMMessage)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("PATCH /v1/dms/{conversation}/messages/{message}", accessAuthenticated, hf(s.handleEditDMMessage)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("DELETE /v1/dms/{conversation}/messages/{message}", accessAuthenticated, hf(s.handleRemoveDMMessage)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("POST /v1/dms/{conversation}/files", accessAuthenticated, hf(s.handleUploadDMFile)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/{conversation}/files/{file}", accessAuthenticated, hf(s.handleGetDMFileMeta)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		rt("GET /v1/dms/{conversation}/files/{file}/content", accessAuthenticated, hf(s.handleGetDMFile)).policy(agentsRefusedByDMGuard, breakGlassRefused),
		// Personal blocks (issue #1832, docs/design/blocks.md): the caller's
		// own list, for people with a full credential; see blocks.go.
		rt("GET /v1/blocks", accessAuthenticated, s.membersOnly(hf(s.handleListBlocks))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("PUT /v1/blocks/{principal_id}", accessAuthenticated, s.membersOnly(hf(s.handlePutBlock))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("DELETE /v1/blocks/{principal_id}", accessAuthenticated, s.membersOnly(hf(s.handleDeleteBlock))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		// Push registrations (issue #1714): the same people-only rule, and the
		// same limiter. The config is the one route any signed-in caller may
		// read: nothing in it is secret. "mine" is a literal, so the mux never
		// hands it to {id} (which has no GET anyway). Not previewable, not in
		// setupScopeRoutes, not in the admin catalog.
		rt("GET /v1/push/config", accessAuthenticated, hf(s.handleGetPushConfig)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/push/registrations", accessAuthenticated, s.membersOnly(hf(s.handleCreatePushRegistration))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("GET /v1/push/registrations/mine", accessAuthenticated, s.membersOnly(hf(s.handleListOwnPushRegistrations))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("PUT /v1/push/registrations/{id}", accessAuthenticated, s.membersOnly(hf(s.handlePutPushRegistration))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("DELETE /v1/push/registrations/{id}", accessAuthenticated, s.membersOnly(hf(s.handleDeletePushRegistration))).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("PUT /v1/channels/{channel}/read-state", accessAuthenticated, hf(s.handlePutReadState)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused).room(roomsRefused),
		rt("PUT /v1/principals/{id}/manifest", accessPermission, hf(s.handlePutManifest)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused).room(roomsInRequest),
		// Operators, or the agent the manifest belongs to (checked in the handler).
		rt("GET /v1/principals/{id}/manifest", accessOperatorOrSelf, hf(s.handleGetManifest)).policy(agentsAllowed, breakGlassRefused),
		// Agent scope re-approval (issue #3151): the settings naming the
		// agent-scope approval channel, the held widenings and their one-shot
		// apply. Every one is agent: refused, has no MCP tool and is outside
		// the admin door's catalog.
		rt("GET /v1/agents/settings", accessPermission, hf(s.handleGetAgentSettings)).needs(schema.PermManageMembers).policy(refuseAgentsScope, breakGlassRefused),
		rt("PUT /v1/agents/settings", accessPermission, hf(s.handlePutAgentSettings)).needs(schema.PermChangeServerSettings).policy(refuseAgentsScope, breakGlassRefused).room(roomsInRequest),
		rt("GET /v1/agents/scope-requests", accessAuthenticated, s.membersOnly(hf(s.handleListAgentScopeRequests))).policy(refuseAgentsScope, breakGlassRefused),
		rt("POST /v1/agents/scope-requests/{id}/apply", accessAuthenticated, s.membersOnly(hf(s.handleApplyAgentScopeRequest))).policy(refuseAgentsScope, breakGlassRefused).room(roomsInRequest),
		// Bot profiles (issue #2925, server-chatbots.md §2.1): written and
		// read by a holder of manage_members, never deleted (there is no
		// DELETE route: a bot is disabled). GET /v1/bots/{id} is the public
		// disclosure, for anyone who shares a channel with the bot; GET
		// /v1/bots/me is the bot's own (botRouteDispositions, issue #2926).
		rt("PUT /v1/principals/{id}/bot-profile", accessPermission, hf(s.handlePutBotProfile)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("GET /v1/principals/{id}/bot-profile", accessPermission, hf(s.handleGetBotProfile)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("GET /v1/bots/me", accessAuthenticated, hf(s.handleGetBotsMe)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /v1/bots/{id}", accessAuthenticated, hf(s.handleGetBot)).policy(agentsAllowed, breakGlassRefused),
		// The channel bot policy (issue #2926, server-chatbots.md §2.5): its
		// own route, for the channel's managers and holders of
		// manage_channels; the general settings route stays
		// manage_channels-only.
		rt("GET /v1/channels/{channel}/bot-policy", accessChannelManager, hf(s.handleGetChannelBotPolicy)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsRefused),
		rt("PUT /v1/channels/{channel}/bot-policy", accessChannelManager, hf(s.handlePutChannelBotPolicy)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsRefused),
		// A server bot's context for one trigger (issue #2926, design
		// §2.2(4)): bot-only, decided in the store in one read transaction.
		// Any other caller is refused in the handler.
		rt("GET /v2/channels/{channel}/messages/{message_id}/context", accessAuthenticated, hf(s.handleGetBotContext)).policy(agentsAllowed, breakGlassRefused).room(roomsRefused),
		rt("POST /v1/principals/{id}/credentials", accessPermission, hf(s.handleCreateCredential)).needs(schema.PermActAsMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("GET /v1/principals/{id}/credentials", accessPermission, hf(s.handleListCredentials)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/credentials/{credential_id}/rotate", accessPermission, hf(s.handleRotateCredential)).needs(schema.PermActAsMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("POST /v1/credentials/{credential_id}/renew", accessPermission, hf(s.handleRenewCredential)).needs(schema.PermActAsMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("DELETE /v1/credentials/{credential_id}", accessPermission, hf(s.handleRevokeCredential)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		// Signing out (issue #439): the caller revokes the credential the
		// request came with. More specific than the route above, so the mux
		// never hands "current" to it as an id.
		rt("DELETE /v1/credentials/current", accessAuthenticated, hf(s.handleRevokeCurrentCredential)).policy(agentsAllowed, breakGlassRefused),
		// Your sign-ins (issue #496): the caller lists its own live
		// credentials and ends any one of them by id; another's id is 404,
		// as one never issued (checked in the store). There is no GET of one
		// credential, and ending one has a segment more than the operator's
		// revoke above, so neither route meets another in the mux.
		rt("GET /v1/credentials/mine", accessAuthenticated, hf(s.handleListOwnCredentials)).policy(agentsAllowed, breakGlassRefused),
		// End visit (issue #705): a guest ends its own visit; anyone else is
		// not a guest (checked in the handler). The entry routes are #710's.
		rt("POST /v1/guest/end", accessAuthenticated, hf(s.handleEndVisit)).policy(agentsAllowed, breakGlassRefused),
		// Create an account during a visit (issue #711): the guest itself,
		// with a name and a password, over HTTPS or loopback; anyone else is
		// not a guest (checked in the handler). See conversion.go.
		rt("POST /v1/guest/convert", accessAuthenticated, hf(s.handleConvertGuest)).policy(agentsAllowed, breakGlassRefused),
		rt("DELETE /v1/credentials/mine/{id}", accessAuthenticated, hf(s.handleRevokeOwnCredential)).policy(agentsAllowed, breakGlassRefused),
		// Disabling a principal and mass revocation (issue #101).
		rt("POST /v1/principals/{id}/disable", accessPermission, hf(s.handleDisablePrincipal)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/principals/{id}/enable", accessPermission, hf(s.handleEnablePrincipal)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		// Deleting an account is disabling and hiding it (issue #445): one
		// principal, or every principal from an invite or with a name
		// prefix. The list shows them all, hidden ones on request. The bulk
		// route has one segment fewer than the per-id ones, so the two never
		// meet in the mux; POST /v0/principals is another version.
		rt("POST /v1/principals/{id}/hide", accessPermission, hf(s.handleHidePrincipal)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/principals/hide", accessPermission, hf(s.handleHidePrincipals)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		// The community's member list (issue #983): any member; see_member_directory
		// decides everyone versus the may-know list, manage_members the operator fields.
		rt("GET /v1/directory/members", accessAuthenticated, s.directoryRoute(hf(s.handleListDirectoryMembers))).asPreviewable().policy(agentsManifest, breakGlassRefused),
		rt("GET /v1/principals", accessPermission, hf(s.handleListPrincipals)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		// Operators, or the principal itself: "sign out everywhere" (issue
		// #439; checked in the handler).
		rt("POST /v1/principals/{id}/credentials/revoke-all", accessOperatorOrSelf, hf(s.handleRevokeAllCredentials)).policy(agentsManifest, breakGlassRefused),
		// The owner's one step revoking everything {id} issued to others
		// (ADR-014 O13, issue #1024): what a demotion, a disable or
		// act_as_members going listed. See disable.go.
		rt("POST /v1/principals/{id}/issued/revoke-all", accessOwner, hf(s.handleRevokeIssued)).policy(agentsRefusedByClass, breakGlassRefused),
		// The audit export needs read_audit_log (ADR-014 design §7.2), an
		// owner's alone by default, and a recent proof from anyone but an
		// owner (reauthNonOwners): the trail names every member and every
		// private channel.
		rt("GET /v1/audit", accessPermission, hf(s.handleExportAudit)).wasOwnerRoute().needs(schema.PermReadAuditLog).policy(agentsManifest, breakGlassRefused),
		// The permission audit view (Permissions V2 B7a-4, issue #3253): a
		// page of the trail narrowed to a category, newest first, with the
		// export's guard. See audit_permissions.go.
		rt("GET /v1/audit/permissions", accessPermission, hf(s.handlePermissionAudit)).needs(schema.PermReadAuditLog).policy(agentsManifest, breakGlassRefused),
		// The permissions document (ADR-014, docs/design/admin-roles.md
		// §8.2): any operator reads it; changing it needs
		// change_server_settings, and the operator column an owner (checked in
		// the handler and the store). See permissions.go.
		rt("GET /v1/permissions", accessOperator, hf(s.handleGetPermissions)).policy(agentsManifest, breakGlassRefused),
		// Who can, and why (Permissions V2 B7a-2, issue #3251): whether a
		// person or an agent may do one action now, and the chain behind
		// it. Any human but a guest asks about themselves; asking about
		// someone else is the preview's rule (lookAtTarget). Agents are
		// refused (agents_no_why). A read: not previewable, no proof. See
		// permissions_why.go.
		rt("GET /v1/permissions/why", accessAuthenticated, s.membersOnly(hf(s.handlePermissionsWhy))).policy(agentsRefused(denyAgentWhy, "agents cannot ask who can and why"), breakGlassRefused).room(roomsRefusedQueryID),
		// The admin door (issue #1326, ai-administrators §3.4): humans and
		// agents alike. What it may run is the catalog's, each action
		// judged by its own route's class, handler and store once
		// dispatched; its own checks are the caller's grant, the gate and
		// the one-shot run.
		rt("GET /v1/admin/actions", accessAuthenticated, s.membersOnly(hf(s.handleAdminCatalog))).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/admin/actions", accessAuthenticated, s.membersOnly(hf(s.handleSubmitAdminAction))).policy(agentsManifest, breakGlassRefused).room(roomsInRequest),
		rt("POST /v1/admin/actions/{approval_id}/run", accessAuthenticated, s.membersOnly(hf(s.handleRunAdminAction))).policy(agentsManifest, breakGlassRefused),
		rt("PUT /v1/permissions", accessPermission, hf(s.handlePutPermissions)).needs(schema.PermChangeServerSettings).policy(agentsManifest, breakGlassRefused),
		// The setup choice (Permissions V2 B1b, issue #2675): an owner's,
		// once, re-read with the stored choice inside the write. See
		// permissions_setup.go.
		rt("PUT /v1/permissions/setup", accessOwner, hf(s.handlePutPermissionsSetup)).policy(agentsRefusedByClass, breakGlassRefused),
		rt("POST /v1/hooks", accessPermission, hf(s.handleCreateHook)).needs(schema.PermActAsMembers).policy(agentsRefusedByClass, breakGlassRefused).room(roomsInRequest),
		rt("GET /v1/hooks", accessPermission, hf(s.handleListHooks)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		rt("DELETE /v1/hooks/{id}", accessPermission, hf(s.handleRevokeHook)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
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
		rt("POST /v1/invites", accessAuthenticated, s.membersOnly(hf(s.handleCreateInvite))).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v2/invites", accessAuthenticated, s.membersOnly(hf(s.handleCreateMemberLink))).policy(agentsManifest, breakGlassRefused).room(roomsInRequest),
		rt("GET /v2/invites", accessAuthenticated, s.membersOnly(hf(s.handleListMemberLinks))).policy(agentsManifest, breakGlassRefused),
		rt("POST /v2/invites/preview", accessExempt, hf(s.handlePreviewMemberLink)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /v2/invites/{id}/joiners", accessAuthenticated, hf(s.handleMemberLinkJoiners)).policy(agentsManifest, breakGlassRefused),
		// Member link requests (Permissions V2 B2b, issue #2949): a member
		// who may not make member links asks for one, lists their requests
		// (a holder of manage_members lists all), and claims an approved
		// one's link, once. People who are members only; the store decides
		// everything else. See link_requests.go.
		rt("POST /v2/invites/requests", accessAuthenticated, s.membersOnly(hf(s.handleCreateLinkRequest))).policy(agentsRefusedByHandler(denyAgentInvites), breakGlassRefused),
		rt("GET /v2/invites/requests", accessAuthenticated, s.membersOnly(hf(s.handleListLinkRequests))).policy(agentsRefusedByHandler(denyAgentInvites), breakGlassRefused),
		rt("POST /v2/invites/requests/{id}/claim", accessAuthenticated, s.membersOnly(hf(s.handleClaimLinkRequest))).policy(agentsRefusedByHandler(denyAgentInvites), breakGlassRefused),
		rt("GET /v1/invites", accessAuthenticated, hf(s.handleListInvites)).policy(agentsRefusedByHandler(denyAgentInvites), breakGlassRefused),
		rt("DELETE /v1/invites/{id}", accessAuthenticated, hf(s.handleCloseInvite)).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/invites/preview", accessExempt, hf(s.handlePreviewInvite)).policy(agentsAllowed, breakGlassRefused),
		// v2 (issue #707) makes the account with a password, taken with the
		// name, over HTTPS or loopback only. v1 makes nothing: it answers
		// 409 password_required to every request (#713, design §7.6 B1).
		rt("POST /v1/invites/redeem", accessExempt, hf(s.handleRedeemInvite)).policy(agentsAllowed, breakGlassRefused),
		// Guest entry (issue #710): the front door, Join as guest from the
		// bare address and through an invite. Exempt, limited and bounded as
		// redeem is; the store checks the policy again in the transaction
		// that starts the visit. See join.go. Create an account from the
		// bare address (issue #711) is exempt too, takes a password with the
		// name, over HTTPS or loopback only, and is limited before any
		// hashing.
		rt("GET /v1/join", accessExempt, hf(s.handleJoinInfo)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/join/guest", accessExempt, hf(s.handleJoinGuest)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/join/account", accessExempt, hf(s.handleJoinAccount)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/invites/redeem-guest", accessExempt, hf(s.handleRedeemInviteGuest)).policy(agentsAllowed, breakGlassRefused),
		// The joining settings (reading is for operators, changing is for
		// owners; issue #790), the guest list and ending visits: operators.
		// The bulk end has one segment fewer than the per-id one, so the two
		// never meet in the mux.
		rt("GET /v1/join/settings", accessOperator, hf(s.handleGetJoinSettings)).policy(agentsManifest, breakGlassRefused),
		// Changing them needs change_server_settings (ADR-014 design §7.2),
		// an owner's alone by default; a member is told "owner required",
		// as before.
		rt("PUT /v1/join/settings", accessPermission, hf(s.handlePutJoinSettings)).wasOwnerRoute().needs(schema.PermChangeServerSettings).policy(agentsManifest, breakGlassRefused).room(roomsInRequest),
		// The temporary-room settings (issue #3233), read and written as the
		// joining settings are. The AI-admin door does not offer them.
		rt("GET /v1/temporary-rooms/settings", accessOperator, hf(s.handleGetTemporaryRoomSettings)).policy(agentsRefusedByClass, breakGlassRefused),
		rt("PUT /v1/temporary-rooms/settings", accessPermission, hf(s.handlePutTemporaryRoomSettings)).needs(schema.PermChangeServerSettings).policy(agentsRefusedByClass, breakGlassRefused),
		// Making a temporary room from a lobby, and its owner's changes to it
		// (issue #3234). The first decides everything in the store's one
		// transaction; the second is a channel manager's route, addressed by
		// the room's id.
		rt("POST /v1/channels/{lobby}/temporary-rooms", accessAuthenticated, s.membersOnly(hf(s.handleCreateTemporaryRoom))).policy(refuseAgentsTemporaryRooms, breakGlassRefused).room(roomsByPath),
		rt("PUT /v1/temporary-rooms/{id}", accessChannelManager, hf(s.handlePutTemporaryRoom)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPath),
		// Joining a member-visible room, the only way into one but being
		// added (issue #3235).
		rt("POST /v1/temporary-rooms/{id}/join", accessAuthenticated, s.membersOnly(hf(s.handleJoinTemporaryRoom))).policy(agentsManifest, breakGlassRefused).room(roomsByPath),
		// Ending a room, which a manager of its lobby may do too, and reading
		// a closed one's messages, for a holder of manage_channels or of
		// read_audit_log: the store asks for either (issue #3236).
		rt("DELETE /v1/temporary-rooms/{id}", accessChannelManager, hf(s.handleEndTemporaryRoom)).policy(refuseAgentsChannelAdmin, breakGlassRefused).room(roomsByPathOrLobby),
		rt("GET /v1/temporary-rooms/{id}/messages", accessOperator, hf(s.handleReadTemporaryRoom)).policy(agentsRefusedByClass, breakGlassRefused).room(roomsByPath),
		rt("GET /v1/guests", accessPermission, hf(s.handleListGuests)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("POST /v1/guests/{id}/end", accessPermission, hf(s.handleEndGuest)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("POST /v1/guests/end", accessPermission, hf(s.handleEndGuests)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		// A conversion permit (issue #711): an operator lets one live guest
		// create an account although its origin's policy is closed. See
		// conversion.go.
		rt("POST /v1/guests/{id}/conversion-permit", accessPermission, hf(s.handleCreateConversionPermit)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("POST /v2/invites/redeem", accessExempt, hf(s.handleRedeemInviteV2)).policy(agentsAllowed, breakGlassRefused).room(roomsInRequest),
		// Password sign-in (issue #707): exempt, as the invite routes are,
		// and limited before any hashing; over HTTPS or loopback only. A
		// member's right password answers a credential, an operator's only a
		// challenge for the second factor. See login.go.
		rt("POST /v1/login", accessExempt, hf(s.handleLogin)).policy(agentsAllowed, breakGlassRefused),
		// Passwords (issue #708): a member's first password with an
		// operator's enrollment link, a change with the current one, and the
		// recent-password proof, for any authenticated person (the handler
		// refuses agents and guests); a reset with an operator's reset link,
		// exempt, as the other code routes are. All over HTTPS or loopback
		// only. See password_recovery.go.
		rt("POST /v1/password/mine", accessAuthenticated, hf(s.handleSetPassword)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("PUT /v1/password/mine", accessAuthenticated, hf(s.handleChangePassword)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("POST /v1/password/reset", accessExempt, hf(s.handleResetPassword)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /v1/password/recovery/codes", accessAuthenticated, hf(s.handleRecoveryCodeStatus)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("POST /v1/password/recovery/codes", accessAuthenticated, hf(s.handleGenerateRecoveryCodes)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("POST /v1/password/recovery/codes/redeem", accessExempt, hf(s.handleRedeemRecoveryCode)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/password/recovery/requests", accessExempt, hf(s.handleRequestPasswordRecovery)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /v1/password/recovery/instructions", accessExempt, hf(s.handleGetRecoveryInstructions)).policy(agentsAllowed, breakGlassRefused),
		rt("GET /v1/password/recovery/requests", accessPermission, hf(s.handleListRecoveryRequests)).needs(schema.PermActAsMembers).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/password/recovery/requests/{id}/issue", accessPermission, hf(s.handleIssueRecoveryResetLink)).needs(schema.PermActAsMembers).policy(agentsManifest, breakGlassRefused),
		rt("DELETE /v1/password/recovery/requests/{id}", accessPermission, hf(s.handleDismissRecoveryRequest)).needs(schema.PermActAsMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("PUT /v1/password/recovery/instructions", accessPermission, hf(s.handlePutRecoveryInstructions)).needs(schema.PermChangeServerSettings).policy(agentsRefusedByClass, breakGlassRefused),
		rt("POST /v1/reauth", accessAuthenticated, hf(s.handleReauth)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		// Passkeys (ADR-025, issue #3084): registration and management. The
		// store decides who may, on a standing proof; nothing here signs
		// anyone in. passkeyCaller refuses an agent (human_required) after
		// passwordRoute's HTTPS check, as passwordCaller does; the routes on
		// another's passkeys are permission routes no agent holds, and the
		// admin door dispatches none of them (ADR-025 decision 7).
		// /.well-known/webauthn is always 404 (design §6.2).
		rt("POST /v1/passkeys/register/begin", accessAuthenticated, hf(s.handleBeginPasskeyRegistration)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("POST /v1/passkeys/register/finish", accessAuthenticated, hf(s.handleFinishPasskeyRegistration)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("GET /v1/passkeys/mine", accessAuthenticated, hf(s.handleListOwnPasskeys)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("PUT /v1/passkeys/mine/{id}", accessAuthenticated, hf(s.handleRenameOwnPasskey)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("DELETE /v1/passkeys/mine/{id}", accessAuthenticated, hf(s.handleRemoveOwnPasskey)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("GET /v1/principals/{id}/passkeys", accessPermission, hf(s.handleListPrincipalPasskeys)).needs(schema.PermActAsMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("DELETE /v1/passkeys/{id}", accessPermission, hf(s.handleRemovePrincipalPasskey)).needs(schema.PermActAsMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("GET /.well-known/webauthn", accessExempt, hf(handleWellKnownWebAuthn)).policy(agentsAllowed, breakGlassRefused),
		// Operator administration of invites (issue #438): who joined through
		// an invite, disabling them or everyone a person invited, the right to
		// invite, and the pause switch. Operators only; GET /v1/invites and
		// DELETE /v1/invites/{id} above serve operators everyone's invites.
		rt("GET /v1/invites/{id}/principals", accessPermission, hf(s.handleInviteJoiners)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("POST /v1/invites/{id}/disable-joiners", accessPermission, hf(s.handleDisableJoiners)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		rt("POST /v1/principals/{id}/disable-invitees", accessPermission, hf(s.handleDisableInvitees)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		rt("PUT /v1/principals/{id}/invite-permission", accessPermission, hf(s.handleInvitePermission)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		// A person's voice switch (issue #984): immediate effect on live media.
		rt("PUT /v1/principals/{id}/voice-permission", accessPermission, hf(s.handleVoicePermission)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		rt("PUT /v1/principals/{id}/dm-permission", accessPermission, hf(s.handlePutDMPermission)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("GET /v1/invites/settings", accessOperator, hf(s.handleGetInviteSettings)).policy(agentsRefusedByClass, breakGlassRefused),
		rt("PUT /v1/invites/settings", accessPermission, hf(s.handlePutInviteSettings)).needs(schema.PermManageMembers).policy(agentsManifest, breakGlassRefused),
		// Sign-in links (issue #493): an operator makes a one-time link that
		// signs a member back into the same account. Preview and redeem are
		// exempt, as an invite's are, and limited the same way. See
		// sign_in_links.go.
		rt("POST /v1/principals/{id}/sign-in-links", accessPermission, hf(s.handleCreateSignInLink)).needs(schema.PermActAsMembers).policy(agentsRefusedByClass, breakGlassRefused),
		rt("POST /v1/sign-in-links/preview", accessExempt, hf(s.handlePreviewSignInLink)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/sign-in-links/redeem", accessExempt, hf(s.handleRedeemSignInLink)).policy(agentsAllowed, breakGlassRefused),
		// Closing one that leaked, without disabling its person.
		rt("DELETE /v1/sign-in-links/{id}", accessPermission, hf(s.handleCloseSignInLink)).needs(schema.PermManageMembers).policy(agentsRefusedByClass, breakGlassRefused),
		// Problem reports (issue #446). Sending one is for people (an agent
		// gets 403 human_required, in the handler); reading and filing them
		// is for operators. conchd never sends a report anywhere.
		rt("POST /v1/reports", accessAuthenticated, hf(s.handleCreateReport)).policy(agentsRefusedByHandler(denyAgentReports), breakGlassRefused),
		rt("GET /v1/reports", accessOperator, hf(s.handleListReports)).policy(agentsManifest, breakGlassRefused),
		rt("GET /v1/reports/{id}", accessOperator, hf(s.handleGetReport)).policy(agentsManifest, breakGlassRefused),
		rt("PUT /v1/reports/{id}", accessOperator, hf(s.handleUpdateReport)).policy(agentsManifest, breakGlassRefused),
		// Webhook ingest authenticates with its own URL token.
		rt("POST /v1/hooks/{token}", accessExempt, hf(s.handleIngestHook)).policy(agentsAllowed, breakGlassRefused),
		// Approval routes need a credential under AuthRequired but still trust
		// the body's identity fields; binding them to the caller is issue #92.
		// These are the human surface for approvals. Agents request and observe
		// approvals through MCP, where the manifest and membership gates apply,
		// so an agent credential is refused here (issue #79).
		rt("POST /v1/approvals", accessAuthenticated, s.membersOnly(hf(s.handleCreateApproval))).policy(refuseAgentsApprovals, breakGlassRefused).room(roomsInRequest),
		rt("GET /v1/approvals", accessAuthenticated, s.membersOnly(hf(s.handleListOpenApprovals))).policy(refuseAgentsApprovals, breakGlassRefused),
		rt("GET /v1/approvals/{id}", accessAuthenticated, s.membersOnly(hf(s.handleGetApproval))).policy(refuseAgentsApprovals, breakGlassRefused),
		rt("POST /v1/approvals/{id}/decisions", accessAuthenticated, s.membersOnly(hf(s.handleCastDecision))).policy(refuseAgentsApprovals, breakGlassRefused),
		// /mcp has its own bearer authentication (mcp.go) and is not wrapped.
		rt("/mcp", accessExempt, s.mcpHandler()).policy(agentsManifest, breakGlassRefused).room(roomsInRequest),
		// Device links (issue #712): a member's own links that sign their
		// account in on another device, made under a recent-password proof.
		// Members only (the handler refuses agents, guests and operators);
		// redeemed by POST /v1/sign-in-links/redeem. See sign_in_links.go.
		rt("POST /v1/sign-in-links/mine", accessAuthenticated, hf(s.handleCreateDeviceLink)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("GET /v1/sign-in-links/mine", accessAuthenticated, hf(s.handleListOwnDeviceLinks)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("DELETE /v1/sign-in-links/mine/{id}", accessAuthenticated, hf(s.handleCloseOwnDeviceLink)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		// Account notices (issue #2042): what the member is told about their
		// own account, such as a password set through a link someone else
		// made. Their own, on a sign-in of their own. See account_notices.go.
		rt("GET /v1/notices/mine", accessAuthenticated, hf(s.handleListAccountNotices)).policy(agentsAllowed, breakGlassRefused),
		rt("DELETE /v1/notices/mine/{id}", accessAuthenticated, hf(s.handleDismissAccountNotice)).policy(agentsAllowed, breakGlassRefused),
		// Operator sign-in and setup (issue #709). The second step of an
		// operator's sign-in and the setup token's redemption are exempt, as
		// the sign-in is, limited before any work and over HTTPS or loopback
		// only; the TOTP enrolment is for a setup-scoped credential, which
		// reaches nothing else (setupScopeRoutes). See operator_auth.go.
		rt("POST /v1/login/totp", accessExempt, hf(s.handleLoginTOTP)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/setup/redeem", accessExempt, hf(s.handleRedeemSetupToken)).policy(agentsAllowed, breakGlassRefused),
		rt("POST /v1/totp/enroll", accessAuthenticated, hf(s.handleEnrollTOTP)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		rt("POST /v1/totp/confirm", accessAuthenticated, hf(s.handleConfirmTOTP)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
		// Turning one's own authenticator off (issue #3093): the password and
		// a current code in the request; refused where the host requires it.
		// passwordCaller refuses an agent with human_required.
		rt("POST /v1/totp/remove", accessAuthenticated, hf(s.handleRemoveTOTP)).policy(agentsRefusedByHandler(schema.ErrorCodeHumanRequired), breakGlassRefused),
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
	"PUT /v1/principals/{id}/sponsor":                              reauthAlways,
	"POST /v1/channels/{channel}/members":                          reauthOperators,
	"PUT /v1/channels/{channel}/members/{principal_id}":            reauthOperators,
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}": reauthAlways,
	"PUT /v1/principals/{id}/manifest":                             reauthAlways,
	"PUT /v1/agents/settings":                                      reauthAlways,    // names the channel that decides what agents may gain (issue #3151)
	"POST /v1/agents/scope-requests/{id}/apply":                    reauthOperators, // an approved widening grants an agent access: an operator's apply, as an operator's claim of a link request
	"PUT /v1/principals/{id}/bot-profile":                          reauthAlways,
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
	"PUT /v1/temporary-rooms/settings":                             reauthAlways,    // lets members start rooms (issue #3233)
	"GET /v1/temporary-rooms/{id}/messages":                        reauthNonOwners, // a closed room's messages, for who was not in it (issue #3236)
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
	// landing channels, within the member allowance) needs no proof either
	// from an ordinary session: the handler decides on the decoded body and
	// refuses anything else. From a kept sign-in every operator member link
	// needs one (ADR-012 step-up amendment, item 1; recentAuthGate).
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
	// read it before ADR-014 without one, still does not on an ordinary
	// session, but does on a kept sign-in (ADR-012 step-up amendment, item
	// 2; recentAuthGate).
	"GET /v1/audit": reauthNonOwners,
	// The permission audit view shows the export's rows, so it has the
	// export's proof rule (issue #3253).
	"GET /v1/audit/permissions": reauthNonOwners,
}
