package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The agent branch of the voice routes (Permissions V2 B4d, issue #3242;
// docs/design/permissions-v2/03-design.md §5.2; ADR-014 A4).
//
// An agent that a manifest gives voice uses the routes a person does, in the
// same order, held to the same caps and limits. Where a route asks a person
// for use_voice, share_screen or use_camera, it asks for an agent:
//
//  1. its manifest: voice.join, and voice_listen or voice_talk in this
//     channel, whichever the route needs (agentVoiceNeeds); a listener never
//     publishes and a talker without voice_listen never receives;
//  2. everyone who stands behind the credential it came with: the agent
//     itself, the host, an enabled owner, or somebody who holds use_voice now and is
//     a member of the channel. Otherwise somebody without voice could make
//     an agent's credential and be heard through it;
//  3. what every member holds, and the agent's own voice switch
//     (store.AgentMediaHeld);
//  4. its manifest's rate limit on voice.join, and for a token a fixed one
//     (agentVoiceSessionLimit) that no manifest loosens.
//
// A refusal by 1 or 2 is the one every agent got before: 403 forbidden,
// audited agents_no_voice. permittedTx is not asked and still answers no for
// an agent. Private calls refuse agents before any of this
// (requireDMCredential), and so does removing somebody from voice (the
// table). What stands is read from the community's own store on every
// request, and nothing here is kept between two.

// agentVoiceReady says whether this server lets any agent into voice. It is
// false until all three of these have landed:
//
//   - #3243: the passes and the revocation hooks judge an agent by the rules
//     above. Until then a pass takes every agent out of a room for being one
//     (voiceEntitlement), and the holder check rotates the room everybody is
//     in for it (InvalidVoiceRooms, not_human), so an agent in voice would
//     break the call for the people in it; and the pass's own reads of
//     share_screen and use_camera (sharesWithheld, camerasWithheld), and the
//     ones the permissions routes make, do not know an agent's;
//   - #3244: an agent's connection is marked as an agent's in LiveKit;
//   - #3245: the terminal client and the web client mark an agent in voice.
//     That is the mark people see (03-design.md §5.2: a client goes by the
//     member record and reads nothing of LiveKit's), so without it somebody
//     hears an agent and takes it for a person.
//
// Three things #3243 must not leave out:
//
//   - an agent that loses one of voice_talk and voice_listen while connected
//     loses that half: its room is rotated, or its permission is written
//     again and the companions and viewers that need the half are put out.
//     Neither a pass nor a manifest write (afterManifestWrite) does anything
//     about it today;
//   - a pass judges the manifest within its sponsor's ceiling, as the routes
//     do (store.AgentVoiceIn), and not the stored one;
//   - voiceAllowed (auth.go), which whoami answers with, says for an agent
//     what the routes would.
//
// While it is false every voice route answers an agent as it always has, 403
// forbidden and agents_no_voice, whatever its manifest holds, and a stored
// voice grant does nothing. It is a constant and not a flag, so no
// configuration opens it. The issue of the three that lands last removes it,
// with Server.agentVoice, after the owner has looked at which agents already
// hold voice grants (docs/manual.md, "Upgrading an existing instance").
const agentVoiceReady = false

// agentVoiceNeed is what a voice route needs of an agent in the channel.
type agentVoiceNeed int

const (
	// The zero value is the need of a route that is not in agentVoiceNeeds:
	// no agent is admitted.
	_ agentVoiceNeed = iota
	// agentVoiceEither: voice_listen or voice_talk.
	agentVoiceEither
	// agentVoiceTalk: voice_talk.
	agentVoiceTalk
)

// agentVoiceNeeds is what each voice route on a channel asks of an agent's
// manifest beside voice.join. Being in the room, seeing who is in it and
// letting go of something need either grant; publishing, and reporting on
// one's own microphone, need voice_talk. A companion is admitted here with
// either and then held to what it asked for (agentVoiceCompanion), and a
// session's token carries only what the agent holds (voiceTerms). The routes
// without a channel, occupancy and the preferences, have checks of their
// own.
var agentVoiceNeeds = map[string]agentVoiceNeed{
	"POST /v1/channels/{channel}/voice/session":           agentVoiceEither,
	"GET /v1/channels/{channel}/voice":                    agentVoiceEither,
	"GET /v1/voice/ws":                                    agentVoiceEither,
	"POST /v1/channels/{channel}/voice/share":             agentVoiceTalk,
	"DELETE /v1/channels/{channel}/voice/share":           agentVoiceEither,
	"POST /v1/channels/{channel}/voice/camera":            agentVoiceTalk,
	"DELETE /v1/channels/{channel}/voice/camera":          agentVoiceEither,
	"POST /v1/channels/{channel}/voice/companion":         agentVoiceEither,
	"DELETE /v1/channels/{channel}/voice/companion":       agentVoiceEither,
	"PUT /v1/channels/{channel}/voice/companion/audio":    agentVoiceTalk,
	"DELETE /v1/channels/{channel}/voice/companion/audio": agentVoiceTalk,
	"POST /v1/channels/{channel}/voice/transmit":          agentVoiceTalk,
	"PUT /v1/channels/{channel}/voice/presence-state":     agentVoiceTalk,
}

// met reports whether v is enough for the route.
func (n agentVoiceNeed) met(v store.AgentVoice) bool {
	switch n {
	case agentVoiceEither:
		return v.Any()
	case agentVoiceTalk:
		return v.Talk
	}
	return false
}

// capAgentVoiceSession keys agentVoiceSessionLimit in the agents' limiter. It
// is not a capability a manifest can name, so no manifest sets, loosens or
// removes the limit.
const capAgentVoiceSession schema.Capability = "voice_session_issue"

// agentVoiceSessionLimit bounds how many voice tokens one agent is issued, of
// every kind together and in every channel: 20 in any minute (D-B4-5). It
// holds whatever rate limit the manifest has on voice.join, or has none.
var agentVoiceSessionLimit = schema.RateLimit{Capability: capAgentVoiceSession, Max: 20, WindowSeconds: 60}

// errAgentVoiceNotGranted is the refusal of an agent that no longer has the
// voice grant its request rests on, or whose credential no longer has makers
// who may stand behind it, found while the request was in flight. It is
// answered as the check on the way in answers it.
var errAgentVoiceNotGranted = errors.New("voice: the agent's manifest or credential does not give it voice here")

// refuseAgentVoice answers an agent that may not use voice: 403 forbidden,
// audited agents_no_voice with the channel, or 0 for a route without one. It
// is the same answer for every reason but one: makersUnknown, an agent whose
// credential is from before the server recorded who stands behind one, is
// told what to do about it, which nothing else would tell its owner.
func (s *Server) refuseAgentVoice(w http.ResponseWriter, r *http.Request, caller store.Principal, channelID int64, makersUnknown bool) {
	s.auditAgentDenial(r.Context(), caller.ID, r.Pattern, "", channelID, denyAgentVoice)
	message := "agents do not use voice"
	if makersUnknown {
		message = "this credential is from before the server recorded who made it, so it cannot be used for voice: make the agent a new credential"
	}
	writeError(w, http.StatusForbidden, errForbidden.Code, message)
}

// agentVoiceCredential is the credential an agent's voice request is judged
// by, and whether agents are let into voice at all: never while agentVoice is
// off, and only for an agent's own call, not one the admin door dispatched
// (that is decided by its admin grant, which gives no voice) or a preview.
func (s *Server) agentVoiceCredential(r *http.Request, caller store.Principal) (int64, bool) {
	if !s.agentVoice {
		return 0, false
	}
	own, ok := ownAgentCall(r)
	if !ok || own.ID != caller.ID {
		return 0, false
	}
	if _, previewing := previewFrom(r.Context()); previewing {
		return 0, false
	}
	return credentialIDFrom(r.Context())
}

// agentVoiceAdmitted is the agent branch of voicePresenceChannel, for a
// caller known to be a member of the channel: the manifest and the makers of
// the credential, then what every member holds and the agent's switch, then
// the manifest's rate limit on voice.join, spent last so that a refused call
// spends nothing. It writes the response and returns false when the request
// must stop.
func (s *Server) agentVoiceAdmitted(w http.ResponseWriter, r *http.Request, caller store.Principal, channelID int64) bool {
	credID, ok := s.agentVoiceCredential(r, caller)
	if !ok {
		s.refuseAgentVoice(w, r, caller, channelID, false)
		return false
	}
	v, err := s.store.AgentVoiceIn(r.Context(), caller.ID, channelID, credID)
	if err != nil {
		slog.ErrorContext(r.Context(), "voice: read an agent's voice grants failed", "principal", caller.ID, "channel", channelID, "error", err)
		writeInternalError(w)
		return false
	}
	if !agentVoiceNeeds[r.Pattern].met(v) {
		s.refuseAgentVoice(w, r, caller, channelID, v.MakersUnknown)
		return false
	}
	return s.agentVoicePermitted(w, r, caller, v.Manifest)
}

// agentVoicePermitted asks use_voice of an agent let through by its manifest
// m, and then spends from m's rate limit on voice.join.
func (s *Server) agentVoicePermitted(w http.ResponseWriter, r *http.Request, caller store.Principal, m schema.AgentManifestV1) bool {
	return s.requireVoicePermission(w, r, caller, schema.PermUseVoice) && s.agentVoiceBudget(w, r, caller, m)
}

// agentVoiceBudget spends one use of voice.join from an agent's manifest m,
// and answers 429 when there is none left.
func (s *Server) agentVoiceBudget(w http.ResponseWriter, r *http.Request, caller store.Principal, m schema.AgentManifestV1) bool {
	if limited := s.spendAgentBudget(r.Context(), caller.ID, routeSubject(r), m, schema.CapabilityVoiceJoin); limited != nil {
		writeRateLimited(w, limited)
		return false
	}
	return true
}

// agentVoiceIssue spends one token of an agent's fixed allowance
// (agentVoiceSessionLimit), and answers 429 when there is none left. It is
// asked just before a token is built, by both routes that build one. A person
// is not counted.
func (s *Server) agentVoiceIssue(w http.ResponseWriter, r *http.Request, caller store.Principal) bool {
	if caller.Kind == store.PrincipalHuman {
		return true
	}
	if limited := s.spendAgentLimit(r.Context(), caller.ID, routeSubject(r), agentVoiceSessionLimit); limited != nil {
		writeRateLimited(w, limited)
		return false
	}
	return true
}

// agentVoiceCompanion holds an agent's companion request to its grants once
// the body says what it asks for: a companion that publishes needs
// voice_talk, and one that receives, a viewer among them, voice_listen. The
// grant is asked again when the token is signed (voiceAudience.within). A
// person is not asked.
func (s *Server) agentVoiceCompanion(w http.ResponseWriter, r *http.Request, caller store.Principal, channel store.Channel, req schema.VoiceCompanionRequestV1) bool {
	if caller.Kind == store.PrincipalHuman {
		return true
	}
	terms, err := s.agentVoiceTerms(r.Context(), caller, channel.ID)
	switch {
	case errors.Is(err, errVoiceNotAllowed):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodeVoiceNotAllowed, "voice is not part of your access to this server",
			refusedPermission(caller, schema.PermUseVoice))
		return false
	case err != nil && !errors.Is(err, errAgentVoiceNotGranted):
		slog.ErrorContext(r.Context(), "voice: read an agent's voice grants failed", "principal", caller.ID, "channel", channel.ID, "error", err)
		writeInternalError(w)
		return false
	}
	publishes := req.Publish == schema.VoiceCompanionPublishScreen
	if err != nil || (publishes && !terms.talk) || (req.Subscribe && !terms.listen) {
		s.refuseAgentVoice(w, r, caller, channel.ID, false)
		return false
	}
	return true
}

// voiceTerms is what a caller may do in a room: a person always both, an
// agent what its manifest says. issuer is the nearest principal but the agent
// who stands behind its credential, for the audit row; 0 when there is none,
// and for a person.
type voiceTerms struct {
	listen, talk bool
	issuer       int64
}

// agentVoiceTerms reads what agent p may do in channelID's voice now, with
// the credential of the request ctx carries. errAgentVoiceNotGranted is
// nothing at all, and errVoiceNotAllowed that members, or this agent, hold no
// use_voice.
func (s *Server) agentVoiceTerms(ctx context.Context, p store.Principal, channelID int64) (voiceTerms, error) {
	credID, ok := credentialIDFrom(ctx)
	if !s.agentVoice || !ok {
		return voiceTerms{}, errAgentVoiceNotGranted
	}
	v, err := s.store.AgentVoiceIn(ctx, p.ID, channelID, credID)
	switch {
	case err != nil:
		return voiceTerms{}, err
	case !v.Any():
		return voiceTerms{}, errAgentVoiceNotGranted
	}
	held, err := s.store.AgentMediaHeld(ctx, p.ID, schema.PermUseVoice)
	switch {
	case err != nil:
		return voiceTerms{}, err
	case !held:
		return voiceTerms{}, errVoiceNotAllowed
	}
	return voiceTerms{listen: v.Listen, talk: v.Talk, issuer: v.Issuer}, nil
}

// canUseMedia is canOrFail for the three permissions of voice, where an agent
// holds what its own voice switch and the member column leave it
// (store.AgentMediaHeld). While agentVoice is off it is canOrFail, which
// answers no for an agent.
func (s *Server) canUseMedia(w http.ResponseWriter, r *http.Request, caller store.Principal, perm schema.Permission) (allowed, ok bool) {
	if !s.agentVoice || caller.Kind != store.PrincipalAgent {
		return s.canOrFail(w, r, caller, perm)
	}
	allowed, err := s.mediaHeld(r.Context(), caller, perm)
	if err != nil {
		slog.ErrorContext(r.Context(), "voice: an agent's permission check failed", "principal", caller.ID, "permission", perm, "error", err)
		writeInternalError(w)
		return false, false
	}
	return allowed, true
}

// agentClaiming is the agent whose request ctx is, when it is principalID and
// agents are let into voice: how a claim running in the poller, which is
// given an id, tells an agent's from a person's.
func (s *Server) agentClaiming(ctx context.Context, principalID int64) (store.Principal, bool) {
	caller, ok := callerFrom(ctx)
	return caller, s.agentVoice && ok && caller.ID == principalID && caller.Kind == store.PrincipalAgent
}

// agentClaimEntitled is the agent's half of shareEntitled and cameraEntitled:
// perm (share_screen or use_camera), and its place in the room, which is a
// live credential and voice_talk, both read now. notAllowed answers the
// first, and use_voice, and gone the second. A read that fails is an error,
// never a yes.
func (s *Server) agentClaimEntitled(ctx context.Context, agent store.Principal, channelID int64, perm schema.Permission, notAllowed, gone error) error {
	held, err := s.store.AgentMediaHeld(ctx, agent.ID, perm)
	switch {
	case err != nil:
		return err
	case !held:
		return notAllowed
	}
	credID, ok := credentialIDFrom(ctx)
	if !ok {
		return gone
	}
	live, err := s.store.CredentialLive(ctx, credID)
	switch {
	case err != nil:
		return err
	case !live:
		return gone
	}
	terms, err := s.agentVoiceTerms(ctx, agent, channelID)
	switch {
	case errors.Is(err, errVoiceNotAllowed):
		return notAllowed
	case errors.Is(err, errAgentVoiceNotGranted), err == nil && !terms.talk:
		return gone
	}
	return err
}

// roomHasInvalidHolder is what a camera claim asks of its room's session
// holders. While agents are let into voice one of them is not invalid for
// being an agent.
func (s *Server) roomHasInvalidHolder(ctx context.Context, roomID int64) (bool, error) {
	if s.agentVoice {
		return s.store.VoiceRoomHasInvalidHolderButAgents(ctx, roomID, s.voice.now())
	}
	return s.store.VoiceRoomHasInvalidHolder(ctx, roomID, s.voice.now())
}

// mediaHeld is canUseMedia for code that answers for itself.
func (s *Server) mediaHeld(ctx context.Context, p store.Principal, perm schema.Permission) (bool, error) {
	if s.agentVoice && p.Kind == store.PrincipalAgent {
		return s.store.AgentMediaHeld(ctx, p.ID, perm)
	}
	return s.can(ctx, p, perm)
}

// permissionTerms is what principalID may be given in channelID's room by a
// permission conchd writes: a person everything, an agent the halves of
// voice its manifest holds there now. It asks nothing of a credential, which
// a pass does not have; what a revocation ends is not its concern, only that
// a write made for something else gives no more than the grant.
func (s *Server) permissionTerms(ctx context.Context, channelID, principalID int64) (voiceTerms, error) {
	whole := voiceTerms{listen: true, talk: true}
	if !s.agentVoice {
		return whole, nil
	}
	agent, listen, talk, err := s.store.AgentVoiceGrants(ctx, principalID, channelID)
	if err != nil {
		return voiceTerms{}, err
	}
	if !agent {
		return whole, nil
	}
	return voiceTerms{listen: listen, talk: talk}, nil
}

// agentOccupancyAdmitted is the agent branch of the occupancy routes, which
// name no channel: voice in some channel, by the manifest and the makers of
// the credential, then use_voice, then the budget. Which channels it is told
// of is agentVoiceChannels.
func (s *Server) agentOccupancyAdmitted(w http.ResponseWriter, r *http.Request, caller store.Principal) bool {
	credID, ok := s.agentVoiceCredential(r, caller)
	if !ok {
		s.refuseAgentVoice(w, r, caller, 0, false)
		return false
	}
	_, anywhere, err := s.store.AgentVoiceChannels(r.Context(), caller.ID, credID)
	if err != nil {
		slog.ErrorContext(r.Context(), "voice occupancy: read an agent's voice grants failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return false
	}
	if !anywhere.Any() {
		s.refuseAgentVoice(w, r, caller, 0, anywhere.MakersUnknown)
		return false
	}
	return s.agentVoicePermitted(w, r, caller, anywhere.Manifest)
}

// agentVoiceChannels is the channels an agent's occupancy lists now, none
// while members, or this agent, do not hold use_voice.
func (s *Server) agentVoiceChannels(ctx context.Context, agent store.Principal) ([]int64, error) {
	held, err := s.store.AgentMediaHeld(ctx, agent.ID, schema.PermUseVoice)
	if err != nil {
		return nil, err
	}
	credID, ok := credentialIDFrom(ctx)
	if !held || !ok {
		return []int64{}, nil
	}
	ids, _, err := s.store.AgentVoiceChannels(ctx, agent.ID, credID)
	return ids, err
}

// agentPreferencesAdmitted is the agent branch of the voice preferences
// routes: voice.join, and its budget. The document is the agent's own and
// names no channel, so neither a grant in one nor who stands behind the
// credential is asked; the route asks for a self-made credential itself.
func (s *Server) agentPreferencesAdmitted(w http.ResponseWriter, r *http.Request, caller store.Principal) bool {
	if _, ok := s.agentVoiceCredential(r, caller); !ok {
		s.refuseAgentVoice(w, r, caller, 0, false)
		return false
	}
	m, ok, err := s.store.AgentVoiceJoin(r.Context(), caller.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "voice preferences: read an agent's manifest failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return false
	}
	if !ok {
		s.refuseAgentVoice(w, r, caller, 0, false)
		return false
	}
	return s.agentVoiceBudget(w, r, caller, m)
}
