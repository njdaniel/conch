package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Voice sessions (issue #126, docs/design/voice-control-plane.md §3, §4).
//
// A member of a channel asks conchd for a voice session and gets a
// short-lived LiveKit join token for the channel's room: a person who holds
// use_voice, or an agent its manifest gives voice there (agent_voice.go,
// closed for now by agentVoiceReady). conchd is the only
// authority on who may join; LiveKit only moves audio. Nothing in this file
// logs or audits a token or the API secret.

// voiceTokenLifetime is how long a join token is valid after it is issued.
// LiveKit adds 60 seconds of leeway to the expiry and the not-before time
// (design note §10, finding 6), so a token can start a connection for about
// 75 seconds; the not-before time is deliberately not backdated.
const voiceTokenLifetime = 15 * time.Second

// voiceIdentity is the LiveKit participant identity of a principal: one
// principal, one connection per room.
func voiceIdentity(principalID int64) string { return "p" + strconv.FormatInt(principalID, 10) }

// handleVoiceSession serves POST /v1/channels/{channel}/voice/session.
//
// The order of the checks is part of the contract. Everything that depends on
// who is asking comes first, so a caller who is not a member of the channel
// gets the unknown-channel 404 whether or not voice is configured or LiveKit
// is up, and learns nothing about voice. Only then do the checks that depend
// on conchd's own setup run. A refusal issues nothing: no room row, no
// LiveKit call, no audit event (an agent's denial is the one audit row, and
// it records the denial, not a session).
func (s *Server) handleVoiceSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Counted for the metrics whatever the answer: tokens issued, or refused
	// for any reason (metrics.go).
	issued := false
	defer func() { s.metrics.voiceSession(issued) }()
	channel, caller, ok := s.voiceClaimCaller(w, r)
	if !ok {
		return
	}

	// Which join of the person's this is for (issue #3879, voice_join.go). No
	// body names none.
	r.Body = http.MaxBytesReader(w, r.Body, voiceReportMaxBytes)
	req, err := schema.DecodeVoiceSessionRequestV1(r.Body)
	if err != nil {
		writeVoiceBodyError(w, err, "request body must be empty or a voice session request with an optional join_id and rejoin")
		return
	}
	// A device the person has left behind: nothing is asked of LiveKit for it.
	if req.Rejoin && s.voice.joinReplaced(channel.ID, caller.ID, req.JoinID) {
		writeVoiceSessionReplaced(w)
		return
	}

	if !s.agentVoiceIssue(w, r, caller) {
		return
	}

	resp, issue, err := s.voiceSession(ctx, caller, channel)
	switch {
	case errors.Is(err, errAgentVoiceNotGranted):
		// The agent's grant, or a maker of its credential, was lost while
		// LiveKit was being asked: the answer it would have got up front.
		s.refuseAgentVoice(w, r, caller, channel.ID, false)
		return
	case errors.Is(err, errVoiceChannelArchived):
		// Archived between the check and the token (issue #844).
		writeError(w, http.StatusConflict, errChannelArchived.Code, errChannelArchived.Message)
		return
	case errors.Is(err, errVoiceNotAllowed):
		// Lost use_voice while LiveKit was being asked: the answer a person
		// without voice gets up front.
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodeVoiceNotAllowed, "voice is not part of your access to this server",
			refusedPermission(caller, schema.PermUseVoice))
		return
	case errors.Is(err, errVoiceNoLongerEntitled):
		// Removed, disabled or signed out while LiveKit was being asked: the
		// same answer as if it had happened before the request.
		writeChannelNotFound(w)
		return
	case errors.Is(err, errVoiceRoomChanging):
		// The room was rotated away on every attempt; asking again later
		// gets the new one. Nothing was issued.
		writeError(w, http.StatusServiceUnavailable, schema.ErrorCodeVoiceUnavailable, "voice is temporarily unavailable")
		return
	case errors.Is(err, livekit.ErrUnavailable):
		// A caller who hung up cancels the LiveKit call; that is not an
		// outage and must not look like one in the log. Otherwise the error
		// text names the LiveKit method and the transport failure; it carries
		// no token and no secret.
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "voice: livekit unavailable", "channel", channel.ID, "error", err)
		}
		writeError(w, http.StatusServiceUnavailable, schema.ErrorCodeVoiceUnavailable, "voice is temporarily unavailable")
		return
	case err != nil:
		slog.ErrorContext(ctx, "voice: build session failed", "channel", channel.ID, "error", err)
		writeInternalError(w)
		return
	}

	// The join becomes the current one here, in the order the sessions are
	// issued: before the caller has a token to connect with. A rejoin that
	// another join has overtaken since gets none, and no row.
	undoJoin, ok := s.voice.admitJoin(channel.ID, caller.ID, req)
	if !ok {
		writeVoiceSessionReplaced(w)
		return
	}

	// The audit row is written before the response, and a failure to write it
	// withholds the tokens: a session conchd cannot account for is not issued.
	detail := fmt.Sprintf("channel=%d identity=%s grants=%s", channel.ID, resp.Identity, strings.Join(issue.labels, ",")) + issue.issuedBy()
	if _, err := s.store.AppendAuditEvent(context.WithoutCancel(ctx), auditActor(ctx),
		store.AuditVoiceSessionIssued, fmt.Sprintf("channel:%d", channel.ID), detail); err != nil {
		undoJoin()
		slog.ErrorContext(ctx, "voice: audit voice_session_issued failed", "channel", channel.ID, "error", err)
		writeInternalError(w)
		return
	}
	slog.InfoContext(ctx, "voice: session issued", "principal", caller.ID, "channel", channel.ID)
	issued = true
	// The body carries bearer tokens: never cached.
	writeSecretJSON(w, http.StatusOK, resp)
}

// voiceSessionCaller is the check of who is asking that the session,
// transmit-report and presence-state endpoints share, so they cannot drift apart:
// the checks every voice route makes of the caller (voicePresenceChannel), and
// then that voice is configured. It resolves the channel from the request
// path, writes the response and returns false when the request must stop.
//
// The order is part of the contract. Everything that depends on who is asking
// comes first, so a caller who is not a member of the channel gets the
// unknown-channel 404 whether or not voice is configured, and learns nothing
// about voice. Only a member is told that voice is not set up.
func (s *Server) voiceSessionCaller(w http.ResponseWriter, r *http.Request) (store.Channel, store.Principal, bool) {
	channel, caller, ok := s.voicePresenceChannel(w, r, r.PathValue("channel"), nil)
	if !ok {
		return store.Channel{}, store.Principal{}, false
	}
	if s.lk == nil {
		writeError(w, http.StatusServiceUnavailable, schema.ErrorCodeVoiceNotConfigured, "voice is not configured on this server")
		return store.Channel{}, store.Principal{}, false
	}
	return channel, caller, true
}

// errVoiceChannelArchived is voiceGrantOnce's refusal when the channel was
// archived between the handler's check and the token being signed (issue
// #844). Answered as 409 channel_archived; nothing is issued.
var errVoiceChannelArchived = errors.New("voice: the channel is archived")

// voiceClaimCaller is voiceSessionCaller for the routes that claim something
// in voice: a session, a share, a camera, a companion. After the caller is
// known to be a member who may use voice (so a non-member got the
// unknown-channel 404 first and learns nothing), it refuses an archived
// channel with 409 channel_archived (issue #844), before any token is signed,
// any room is created and any holder recorded. The routes that let go
// (DELETE companion, the stop routes) and the transmit report use
// voiceSessionCaller and keep working in an archived channel.
func (s *Server) voiceClaimCaller(w http.ResponseWriter, r *http.Request) (store.Channel, store.Principal, bool) {
	channel, caller, ok := s.voiceSessionCaller(w, r)
	if !ok {
		return store.Channel{}, store.Principal{}, false
	}
	// The archived check of voice: channel came from ChannelByName in
	// voicePresenceChannel, read just now.
	if channel.Archived() {
		writeError(w, http.StatusConflict, errChannelArchived.Code, errChannelArchived.Message)
		return store.Channel{}, store.Principal{}, false
	}
	return channel, caller, true
}

// voiceChannelStillLive reports whether the channel is not archived now, read
// from the store: the re-check of a claim in flight.
func (s *Server) voiceChannelStillLive(ctx context.Context, channelID int64) (bool, error) {
	ch, err := s.store.ChannelByID(ctx, channelID)
	if err != nil {
		return false, err
	}
	return !ch.Archived(), nil
}

// voicePresenceChannel resolves the channel for a voice request and applies
// the checks of the caller that every voice route shares, in one order: a
// verified caller, then the unknown-channel 404 for a non-member, then an
// agent's own checks (agentVoiceAdmitted), or the refusal of a person without
// voice. The session and transmit-report endpoints go through it
// (voiceSessionCaller), as do the presence snapshot and its socket. It writes
// the response and returns false when the request must stop. With
// authentication off there is no verified caller, the identity would be
// whatever the request says, and voice is never anonymous: refused, before
// the channel is looked at.
//
// For the socket, afterLookup runs between the channel lookup and the
// membership check: the caller subscribes there, so a removal that lands
// during the checks closes the subscription (see handleVoiceWS).
func (s *Server) voicePresenceChannel(w http.ResponseWriter, r *http.Request, name string, afterLookup func(store.Channel, store.Principal) bool) (store.Channel, store.Principal, bool) {
	ctx := r.Context()
	caller, ok := callerFrom(ctx)
	if !ok {
		writeError(w, http.StatusBadRequest, schema.ErrorCodeVoiceRequiresAuth, "voice requires authentication")
		return store.Channel{}, store.Principal{}, false
	}
	channel, err := s.store.ChannelByName(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return store.Channel{}, store.Principal{}, false
	}
	if err != nil {
		logStoreErr(ctx, "voice: find channel failed", err)
		writeInternalError(w)
		return store.Channel{}, store.Principal{}, false
	}
	if afterLookup != nil && !afterLookup(channel, caller) {
		return store.Channel{}, store.Principal{}, false
	}
	member, err := s.callerIsMember(r, channel.ID)
	if err != nil {
		slog.ErrorContext(ctx, "voice: check membership failed", "error", err)
		writeInternalError(w)
		return store.Channel{}, store.Principal{}, false
	}
	if !member {
		// Operators get no exemption. A non-member agent is audited as such.
		s.auditAgentNonMember(r, "", channel.ID)
		writeChannelNotFound(w)
		return store.Channel{}, store.Principal{}, false
	}
	// An agent's voice is its manifest's to give (ADR-014 A4, issue #3242),
	// and whether it may see who is talking is part of that; any kind of
	// principal added later has no voice until someone decides it does. The
	// refusal is audited. Checked after membership, so a non-member learns
	// nothing about the channel from this answer.
	if caller.Kind != store.PrincipalHuman {
		if !s.agentVoiceAdmitted(w, r, caller, channel.ID) {
			return store.Channel{}, store.Principal{}, false
		}
		return channel, caller, true
	}
	// A person who does not hold use_voice (ADR-014 design §7.3): the role's
	// cell, or the person's brake (voice_allowed, issue #437), which can()
	// ANDs in for members and operators and skips for owners. Checked here,
	// after membership and after the agent refusal, so that every voice route
	// inherits it in the same order: a non-member still gets the 404, and only
	// a member learns that voice is withheld. One code, whichever check said
	// no. The caller is the principal as resolved for this request and the
	// document is read now, so the grant is fresh. A guest holds nothing
	// (permittedTx answers false for every guest, the security review of
	// #1013), so a guest whose visit allowed voice no longer has it; guests
	// are removed for now (#1005), so this only narrows access.
	if !s.requireVoicePermission(w, r, caller, schema.PermUseVoice) {
		return store.Channel{}, store.Principal{}, false
	}
	return channel, caller, true
}

// requireVoicePermission answers a caller who does not hold perm (use_voice
// or share_screen) with 403 voice_not_allowed carrying the permission, to a
// caller whose role could hold it (design §7.4), and reports whether the
// request may go on. A failed read is a 500: the check fails closed. It is
// the one place the voice routes ask can(), and for an agent what stands in
// its place (canUseMedia).
func (s *Server) requireVoicePermission(w http.ResponseWriter, r *http.Request, caller store.Principal, perm schema.Permission) bool {
	holds, ok := s.canUseMedia(w, r, caller, perm)
	if !ok {
		return false
	}
	if !holds {
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodeVoiceNotAllowed, "voice is not part of your access to this server",
			refusedPermission(caller, perm))
		return false
	}
	return true
}

// handleVoicePresence serves GET /v1/channels/{channel}/voice: the whole voice
// state of the channel. When voice is not configured the snapshot says so
// (configured and available false, no rooms) rather than failing; only a
// caller who passed the membership check sees that.
//
// ?schema= names the version (voicePresenceVersion): v1 by default, v1, v2
// or v3 on request, 400 for anything else, decided before looking up the channel.
func (s *Server) handleVoicePresence(w http.ResponseWriter, r *http.Request) {
	version, ok := voicePresenceVersion(r.URL.Query())
	if !ok {
		writeVoicePresenceSchemaInvalid(w)
		return
	}
	channel, caller, ok := s.voicePresenceChannel(w, r, r.PathValue("channel"), nil)
	if !ok {
		return
	}
	// The caller's own snapshot: why their last share ended is theirs alone.
	snap, err := s.voice.snapshotV(channel.ID, caller.ID, version)
	if err != nil {
		slog.ErrorContext(r.Context(), "voice: built an invalid presence document", "channel", channel.ID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

// writeVoicePresenceSchemaInvalid answers a presence request whose schema
// parameter names no version we serve. It names no channel and no version.
func writeVoicePresenceSchemaInvalid(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "invalid_request", "schema must name a presence document this server serves, given once")
}

// errVoiceNoLongerEntitled is voiceSession's refusal when the caller stopped
// being entitled between the handler's checks and the signing of a token.
var errVoiceNoLongerEntitled = errors.New("voice: caller is no longer entitled")

// errVoiceNotAllowed is the refusal when what stopped them was use_voice:
// answered as the up-front check answers a person without voice, 403
// voice_not_allowed, not as a removal.
var errVoiceNotAllowed = errors.New("voice: caller no longer holds use_voice")

// voiceStillEntitled re-checks, immediately before a token is signed, what the
// handler checked on the way in: the caller is a member of the channel, the
// credential it used is still live (which also covers a disabled principal)
// and it still holds use_voice, which a change of the role's cell or of the
// person's brake can take away in that time (errVoiceNotAllowed).
// Asking LiveKit to create the room can take seconds, and a removal that lands
// in that time must not be answered with a fresh token. A window of
// microseconds remains; closing it for good is the poller's job (issue #127),
// which compares every participant against current membership.
//
// An agent is asked for its manifest and the makers of its credential as well
// (agentVoiceTerms; errAgentVoiceNotGranted), and the terms it is answered
// are the ones its token is signed with, so a grant narrowed meanwhile
// narrows the token. A person's terms are always the whole.
func (s *Server) voiceStillEntitled(ctx context.Context, p store.Principal, ch store.Channel) (voiceTerms, bool, error) {
	member, err := s.store.IsChannelMember(ctx, ch.ID, p.ID)
	if err != nil || !member {
		return voiceTerms{}, false, err
	}
	if credID, ok := credentialIDFrom(ctx); ok {
		live, err := s.store.CredentialLive(ctx, credID)
		if err != nil || !live {
			return voiceTerms{}, false, err
		}
	}
	if p.Kind != store.PrincipalHuman {
		terms, err := s.agentVoiceTerms(ctx, p, ch.ID)
		return terms, err == nil, err
	}
	holds, err := s.can(ctx, p, schema.PermUseVoice)
	if err != nil {
		return voiceTerms{}, false, err
	}
	if !holds {
		return voiceTerms{}, false, errVoiceNotAllowed
	}
	return voiceTerms{listen: true, talk: true}, true, nil
}

// voiceAudience is one room a principal may join in a channel: which audience
// it carries (nil is the whole channel, as on messages), whether the principal
// may publish into it, and how its stored room is found.
type voiceAudience struct {
	audience   *schema.Audience
	canPublish bool
	// label names the grant in the audit detail, e.g. "channel:publish".
	label string
	room  func(context.Context) (store.VoiceRoom, error)
	// companion is nil for the person's own grant. Set, the token is the
	// companion's or the viewer's (voice_companion.go) and canPublish stays
	// false.
	companion *livekit.CompanionJoin
	// noSubscribe is an agent's own grant without voice_listen: it may talk
	// and receives nothing. Never set for a person.
	noSubscribe bool
}

// within is what is left of a for a caller held to t: a itself for a person,
// whose terms are the whole. For an agent it is its own connection with the
// halves it was granted, labelled so, or a companion exactly as it was asked
// for; errAgentVoiceNotGranted when t does not cover that, and
// errVoiceShareNotAllowed when what is missing is share_screen, which a
// companion's token to publish a screen needs of an agent.
func (a voiceAudience) within(t voiceTerms) (voiceAudience, error) {
	if a.companion != nil {
		switch {
		case (a.companion.CanSubscribe && !t.listen) || (a.companion.PublishScreen && !t.talk):
			return voiceAudience{}, errAgentVoiceNotGranted
		case a.companion.PublishScreen && t.agent && !t.share:
			return voiceAudience{}, errVoiceShareNotAllowed
		}
		return a, nil
	}
	if t.listen && t.talk {
		return a, nil
	}
	a.canPublish = a.canPublish && t.talk
	a.noSubscribe = a.noSubscribe || !t.listen
	switch {
	case !a.noSubscribe:
		a.label = "channel:listen"
	case a.canPublish:
		a.label = "channel:talk_only"
	default:
		return voiceAudience{}, errAgentVoiceNotGranted
	}
	return a, nil
}

// gives is what a token for a gives. A companion's names the screen from the
// start, before any share is claimed.
func (a voiceAudience) gives() store.VoiceGiven {
	if a.companion != nil {
		return store.VoiceGiven{Listen: a.companion.CanSubscribe, Talk: a.companion.PublishScreen, Share: a.companion.PublishScreen}
	}
	return store.VoiceGiven{Listen: !a.noSubscribe, Talk: a.canPublish}
}

// voiceIssue is what was issued, for the audit row: a label for each grant,
// and who stands behind an agent's credential when it is not the agent.
type voiceIssue struct {
	labels []string
	issuer int64
}

// issuedBy is the end of the audit detail: " issuer=<id>" for an agent whose
// credential somebody else stands behind, naming the nearest, and nothing
// for anyone else.
func (i voiceIssue) issuedBy() string {
	if i.issuer == 0 {
		return ""
	}
	return " issuer=" + strconv.FormatInt(i.issuer, 10)
}

// voiceAudiences lists the rooms principal p may join in channel ch. In V3
// the only audience is the whole channel and a member may publish. Net rooms
// (V5) are added here: the response is built from this list and nowhere else,
// so there is no second code path.
func (s *Server) voiceAudiences(_ store.Principal, ch store.Channel) []voiceAudience {
	return []voiceAudience{{
		audience:   nil,
		canPublish: true,
		label:      "channel:publish",
		// Not cancellable: once asked for, the room's row is written or
		// found whether or not the caller is still there.
		room: func(ctx context.Context) (store.VoiceRoom, error) {
			return s.store.ChannelVoiceRoom(context.WithoutCancel(ctx), ch.ID)
		},
	}}
}

// voiceRoomAttempts bounds how often one session request starts over because
// the room it was given was rotated away before its token could be signed. A
// rotation is rare; three in a row means something is rotating the room as
// fast as it is created, and the caller is told to try again later.
const voiceRoomAttempts = 3

// errVoiceRoomChanging is voiceSession's refusal when the channel's room was
// rotated on every attempt. It is answered as voice being unavailable.
var errVoiceRoomChanging = errors.New("voice: the channel's room kept changing")

// voiceSession builds the whole response for principal p in channel ch: for
// each room p may join, it makes sure the stored room exists, records p's
// credential as a holder of it, asks LiveKit to create it, and signs a token
// for it. It returns the response and what the audit detail says of it.
//
// The room row is created before LiveKit is asked (the name is the durable
// thing), so a failed CreateRoom can leave a row behind. That is harmless: the
// row is the channel's room from then on and holds no token. CreateRoom runs on every request,
// before the token is signed, because LiveKit forgets empty rooms and loses
// all rooms on restart (design note §3).
func (s *Server) voiceSession(ctx context.Context, p store.Principal, ch store.Channel) (schema.VoiceSessionResponseV1, voiceIssue, error) {
	identity := voiceIdentity(p.ID)
	// Every token is recorded against the credential it was issued under, so
	// a request that carries no credential cannot be accounted for: refused.
	credID, ok := credentialIDFrom(ctx)
	if !ok {
		return schema.VoiceSessionResponseV1{}, voiceIssue{}, errors.New("voice: the request carries no credential to record")
	}
	resp := schema.VoiceSessionResponseV1{
		LivekitURL: s.cfg.LiveKit.URL, Identity: identity,
		// Not a credential: tells a voice client whose screen share to leave
		// unplayed (issue #933).
		CompanionIdentity: voiceParticipantIdentity(p.ID, voiceRoleScreen),
	}
	var issue voiceIssue
	for _, a := range s.voiceAudiences(p, ch) {
		grant, given, err := s.voiceGrant(ctx, p, ch, credID, identity, a)
		if err != nil {
			return schema.VoiceSessionResponseV1{}, voiceIssue{}, err
		}
		resp.Rooms = append(resp.Rooms, grant)
		issue.labels = append(issue.labels, given.label)
		issue.issuer = given.issuer
	}
	if err := resp.Validate(); err != nil {
		return schema.VoiceSessionResponseV1{}, voiceIssue{}, fmt.Errorf("voice: built an invalid response: %w", err)
	}
	return resp, issue, nil
}

// voiceGrant issues one room's grant. Between finding the room and signing
// the token a rotation can retire it (a holder lost their place meanwhile).
// A token for a retired room is worthless at best and, with LiveKit's
// auto-create on, would recreate a name that must stay dead, so the request
// starts over against the channel's new room instead: the holder is recorded
// against a live room (the store refuses a retired one), and liveness is
// checked again after the slow LiveKit call and before the token exists.
//
// A request that asked LiveKit to create a room and then issues no token for
// it must not leave a retired room behind: a rotation that landed between the
// holder being recorded and CreateRoom deleted the room before this request
// created it again, and a stale token would work there until the next sweep.
// So every such exit deletes the room if it is retired (voiceDropIfRetired).
//
// The second answer says what the grant was in the end, for the audit row.
func (s *Server) voiceGrant(ctx context.Context, p store.Principal, ch store.Channel, credID int64, identity string, a voiceAudience) (schema.VoiceRoomGrant, voiceGiven, error) {
	for range voiceRoomAttempts {
		grant, given, again, err := s.voiceGrantOnce(ctx, p, ch, credID, identity, a)
		if err != nil {
			return schema.VoiceRoomGrant{}, voiceGiven{}, err
		}
		if !again {
			return grant, given, nil
		}
	}
	return schema.VoiceRoomGrant{}, voiceGiven{}, errVoiceRoomChanging
}

// voiceGiven is what one signed grant was: its label, and the issuer of the
// terms it was signed with.
type voiceGiven struct {
	label  string
	issuer int64
}

// voiceGrantOnce is one attempt at voiceGrant. again reports that the room
// was rotated under it and the caller should start over.
func (s *Server) voiceGrantOnce(ctx context.Context, p store.Principal, ch store.Channel, credID int64, identity string, a voiceAudience) (grant schema.VoiceRoomGrant, given voiceGiven, again bool, err error) {
	// A caller who has lost their place since the handler checked is turned
	// away before a holder is recorded for them. Recorded first, the row
	// would outlive the refused request and rotate the room at the next
	// sweep, disconnecting everyone for a session that was never issued.
	// (The check after CreateRoom is the one that keeps a token from them.)
	terms, entitled, err := s.voiceStillEntitled(ctx, p, ch)
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: check caller: %w", err)
	}
	if !entitled {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, errVoiceNoLongerEntitled
	}
	if a, err = a.within(terms); err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, err
	}
	// The archived guard of a claim in flight (issue #844), before a holder
	// is recorded and again before the token is signed.
	chLive, err := s.voiceChannelStillLive(ctx, ch.ID)
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: check channel: %w", err)
	}
	if !chLive {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, errVoiceChannelArchived
	}
	room, err := a.room(ctx)
	if errors.Is(err, store.ErrChannelArchived) {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, errVoiceChannelArchived
	}
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: room for channel %d: %w", ch.ID, err)
	}
	// Recorded before anything else is done for the room, and so before
	// a token exists: whoever may hold one is always in the store. Not
	// cancellable, like the room row: a caller who hangs up now must not
	// leave a half-issued session.
	err = s.voice.recordHolder(context.WithoutCancel(ctx), room.ID, p.ID, credID)
	if errors.Is(err, store.ErrVoiceRoomRetired) {
		return schema.VoiceRoomGrant{}, voiceGiven{}, true, nil
	}
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: record holder for channel %d: %w", ch.ID, err)
	}
	if p.Kind == store.PrincipalAgent {
		// Before the caller is checked again below: something lost after
		// that check finds what this token gives (issue #3243).
		s.voice.given.add(room.ID, ch.ID, p.ID, a.gives())
	}
	issued := false
	defer func() {
		if !issued {
			s.voiceDropIfRetired(ctx, room)
		}
	}()
	if err := s.lk.CreateRoom(ctx, room.RoomName); err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, err
	}
	// The poller must know the room is in use before any token for it
	// exists (design note §6): a session issued in the last two minutes.
	s.voice.noteSession(room, p.Kind == store.PrincipalAgent)
	// A temporary room being closed as empty: the checks below then see how
	// that ended.
	s.voice.awaitRoomClose(ctx, ch.ID)
	terms, entitled, err = s.voiceStillEntitled(ctx, p, ch)
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: re-check caller: %w", err)
	}
	if !entitled {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, errVoiceNoLongerEntitled
	}
	// What is signed below is what the caller holds now, and held when the
	// request began.
	if a, err = a.within(terms); err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, err
	}
	// A channel archived while LiveKit was being asked: no token (issue
	// #844); the deferred voiceDropIfRetired cleans up as for any refusal.
	stillLive, err := s.voiceChannelStillLive(ctx, ch.ID)
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: re-check channel: %w", err)
	}
	if !stillLive {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, errVoiceChannelArchived
	}
	live, err := s.store.VoiceRoomLive(ctx, room.ID)
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: re-check room: %w", err)
	}
	if !live {
		return schema.VoiceRoomGrant{}, voiceGiven{}, true, nil
	}
	// What marks an agent's connection as one (issue #3244).
	name, attributes, err := s.voiceMarks(ctx, p)
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, err
	}
	// The last read before signing: a token never lets somebody a moderator
	// muted for everyone publish a microphone (docs/design/moderation.md
	// §12.3). A mute saved after it is for the passes, which look at everybody
	// in the room (repairMutes). A companion's token never names a microphone.
	if a.companion == nil {
		muted, err := s.voice.voiceMuted(ctx, ch.ID, p.ID)
		if err != nil {
			return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: read whether the caller is muted: %w", err)
		}
		if muted {
			a.canPublish, a.label = false, "channel:server_muted"
		}
	}
	// The reported expiry is taken before signing and cut to whole
	// seconds, as the token's is, so it is never later than the token's.
	at := time.Now()
	var metadata string
	if a.companion == nil && room.NetID == 0 {
		metadata = s.lk.PresenceOwner(room.RoomName, identity, credID)
	}
	token, err := s.lk.JoinToken(livekit.JoinParams{
		Identity:    identity,
		Room:        room.RoomName,
		CanPublish:  a.canPublish,
		NoSubscribe: a.noSubscribe,
		Companion:   a.companion,
		Metadata:    metadata,
		Name:        name,
		Attributes:  attributes,
		Lifetime:    voiceTokenLifetime,
	})
	if err != nil {
		return schema.VoiceRoomGrant{}, voiceGiven{}, false, fmt.Errorf("voice: sign token: %w", err)
	}
	issued = true
	return schema.VoiceRoomGrant{
		Room:       room.RoomName,
		Token:      token,
		CanPublish: a.canPublish,
		ExpiresAt:  schema.NewTimestamp(at.Add(voiceTokenLifetime).Truncate(time.Second)),
		Audience:   a.audience,
	}, voiceGiven{label: a.label, issuer: terms.issuer}, false, nil
}

// voiceDropIfRetired is called when a request asked LiveKit to create room
// and is not issuing a token for it. If the room has been retired, the poller
// forgets it and LiveKit is told to delete it, because this request may have
// created it again after the rotation deleted it. A rotation that commits
// after this check deletes the room itself, after our CreateRoom. It runs on
// a bounded context the caller cannot cancel; what it cannot do is left to
// the sweep, which is brought forward.
func (s *Server) voiceDropIfRetired(ctx context.Context, room store.VoiceRoom) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), voiceEvictTimeout)
	defer cancel()
	live, err := s.store.VoiceRoomLive(ctx, room.ID)
	if err != nil {
		slog.ErrorContext(ctx, "voice: could not tell whether a room was retired; the sweep checks", "channel", room.ChannelID, "error", err)
		s.voice.sweepSoon()
		return
	}
	if live {
		return
	}
	s.voice.retireRoom(ctx, room)
	s.voice.deleteRooms(ctx, []store.VoiceRoom{room})
}
