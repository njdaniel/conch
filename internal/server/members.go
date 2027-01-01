package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Channel membership (issue #90, ADR-003). Membership is the visibility
// boundary for channel content. It is enforced only when there is an
// authenticated caller (AuthRequired); with no caller every handler behaves
// as it did before membership existed.
//
// A non-member is told the channel does not exist, with the byte-identical
// response a genuinely unknown channel gets (writeChannelNotFound), so
// membership is never revealed. Operators get no read or post exemption: they
// manage membership and may list any channel's members, nothing more.

// writeChannelNotFound is the single response for "no such channel" and "not a
// member of that channel". Every channel-addressed handler must use it for
// both cases; do not write a separate 404 for either.
func writeChannelNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "channel_not_found", "channel not found")
}

// callerIsMember reports whether the request may use channelID's content: true
// when there is no caller (AuthOff), otherwise whether the caller is a member.
// Operators are not exempt.
func (s *Server) callerIsMember(r *http.Request, channelID int64) (bool, error) {
	caller, ok := callerFrom(r.Context())
	if !ok {
		return true, nil
	}
	return s.store.IsChannelMember(r.Context(), channelID, caller.ID)
}

// channelForCaller resolves the channel named name for a request that reads or
// writes its content. It writes the response and returns false for an unknown
// channel, a channel the caller is not a member of (both the identical 404),
// or a store failure (500, failing closed). Every read or write path over
// channel content must go through it.
//
// An agent caller must additionally pass its manifest (issue #79): capability
// and permission say what the request does, and a member agent whose manifest
// does not allow it gets 403. Membership is checked first, so a non-member
// agent still learns nothing.
//
// The caller's own id for the channel (channel_id, issue #3736) is compared
// last, for the same reason: someone who may not see the channel that holds
// the name now gets the 404 above, never the mismatch.
func (s *Server) channelForCaller(w http.ResponseWriter, r *http.Request, name string, capability schema.Capability, permission schema.ChannelPermission) (store.Channel, bool) {
	ctx := r.Context()
	channel, err := s.store.ChannelByName(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return store.Channel{}, false
	}
	if err != nil {
		logStoreErr(ctx, "channels: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return store.Channel{}, false
	}
	member, err := s.callerIsMember(r, channel.ID)
	if err != nil {
		slog.ErrorContext(ctx, "channels: check membership failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return store.Channel{}, false
	}
	if !member {
		s.auditAgentNonMember(r, capability, channel.ID)
		writeChannelNotFound(w)
		return store.Channel{}, false
	}
	if !s.agentCallerAllowed(w, r, capability, channel.ID, permission) {
		return store.Channel{}, false
	}
	if !channelIDMatches(w, r, channel.ID) {
		return store.Channel{}, false
	}
	return channel, true
}

// channelMembersGate is the gate of GET /v1/channels/{channel}/members and of
// the channel's authors route (design §13.5), written once: it resolves the
// channel and admits a member of it, or a caller holding manage_channels
// (seesAll), or no caller (authentication off). Anyone else, and an unknown
// channel, get the one channel-not-found 404; an agent additionally needs
// messages.read with read on the channel (issue #79), since who else is in a
// channel is channel content. It writes the response and returns ok=false
// when the request may not go on.
func (s *Server) channelMembersGate(w http.ResponseWriter, r *http.Request) (channel store.Channel, seesAll, ok bool) {
	ctx := r.Context()
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return channel, false, false
	}
	if err != nil {
		logStoreErr(ctx, "members: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return channel, false, false
	}
	if dispatchedChannelChanged(r, channel.ID) {
		writeTargetChanged(w)
		return channel, false, false
	}
	caller, authed := callerFrom(ctx)
	// A caller without manage_channels sees only a channel it is in; any
	// other gets the uniform channel-not-found (design §7.3).
	seesAll = !authed
	if authed {
		if seesAll, ok = s.canOrFail(w, r, caller, schema.PermManageChannels); !ok {
			return channel, false, false
		}
	}
	if !seesAll {
		member, err := s.store.IsChannelMember(ctx, channel.ID, caller.ID)
		if err != nil {
			slog.ErrorContext(ctx, "members: check membership failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return channel, false, false
		}
		if !member {
			s.auditAgentNonMember(r, schema.CapabilityMessagesRead, channel.ID)
			writeChannelNotFound(w)
			return channel, false, false
		}
	}
	// The admin door's dispatch is judged by manage_channels above, not by
	// the agent's channel grants (ai-administrators §3.3, list_channel_members).
	if _, dispatched := dispatchedHere(r); !dispatched && !s.agentCallerAllowed(w, r, schema.CapabilityMessagesRead, channel.ID, schema.ChannelPermissionRead) {
		return channel, false, false
	}
	if !channelIDMatches(w, r, channel.ID) {
		return channel, false, false
	}
	return channel, seesAll, true
}

// handleListChannelAuthors serves GET /v1/channels/{channel}/authors?ids=
// (design §13.5, O14d): behind the member list's gate, it names each asked
// id that authored at least one message the caller may read in the channel,
// through the store's message visibility, and omits every other id, known or
// not. At most MaxChannelAuthorIDs ids; more, none, or one that is not a
// positive number is 400 invalid_request. The answer does not depend on who
// the caller may know, and discloses only what a visible message already
// told the channel.
func (s *Server) handleListChannelAuthors(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channel, _, ok := s.channelMembersGate(w, r)
	if !ok {
		return
	}
	ids, err := parseAuthorIDs(r.URL.Query()["ids"])
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	authors, err := s.store.ListChannelAuthors(ctx, channel.ID, readerFor(r, apiV2), ids)
	if err != nil {
		slog.ErrorContext(ctx, "members: list authors failed", "channel", channel.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	out := schema.ChannelAuthorsResponseV1{Authors: make([]schema.ChannelAuthorV1, 0, len(authors))}
	for _, a := range authors {
		out.Authors = append(out.Authors, schema.ChannelAuthorV1{PrincipalID: a.PrincipalID, Name: a.Name, Kind: schema.PrincipalKind(a.Kind),
			AvatarSHA256: a.AvatarSHA256})
	}
	writeJSON(w, http.StatusOK, out)
}

// parseAuthorIDs reads the ids of ?ids=<id>,<id>…, given once or repeated.
func parseAuthorIDs(values []string) ([]int64, error) {
	var ids []int64
	seen := map[int64]bool{}
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
			if err != nil || id <= 0 {
				return nil, errors.New("ids must be a comma-separated list of positive principal ids")
			}
			// The cap is on distinct ids, as the store's is.
			if seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
			if len(ids) > schema.MaxChannelAuthorIDs {
				return nil, fmt.Errorf("at most %d ids may be asked at once", schema.MaxChannelAuthorIDs)
			}
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("ids is required: a comma-separated list of principal ids")
	}
	return ids, nil
}

// handleListChannelMembers serves GET /v1/channels/{channel}/members for
// members of the channel and for operators; anyone else gets the
// channel-not-found response.
func (s *Server) handleListChannelMembers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channel, seesAll, ok := s.channelMembersGate(w, r)
	if !ok {
		return
	}
	caller, authed := callerFrom(ctx)
	members, err := s.store.ListChannelMembers(ctx, channel.ID)
	if err != nil {
		slog.ErrorContext(ctx, "members: list failed", "channel", channel.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	var viewer *store.Principal
	if authed {
		viewer = &caller
	}
	writeJSON(w, http.StatusOK, schema.ListChannelMembersResponseV1{Members: memberDocs(members, viewer, seesAll)})
}

// memberDocs is a channel's member list as viewer sees it, nil for a caller
// with authentication off. The REST list and the events socket's members
// document (issue #515) both come from it, so neither shows more than the
// other. Every viewer sees Manages on every human member; Role (for non-guest
// humans) is shown when the viewer holds manage_channels (seesAll) or
// manages the channel; CanDecide is shown to those and to that member itself
// (issues #450, #790, ADR-010 §7.3, ADR-014 design §7.3).
func memberDocs(members []store.ChannelMember, viewer *store.Principal, seesAll bool) []schema.ChannelMemberV1 {
	viewerManages := seesAll || viewer == nil
	if !viewerManages && viewer.Kind == store.PrincipalHuman && !viewer.IsGuest() && viewer.DisabledAt == nil && viewer.HiddenAt == nil {
		for _, m := range members {
			if m.PrincipalID == viewer.ID && m.Manages {
				viewerManages = true
				break
			}
		}
	}
	docs := make([]schema.ChannelMemberV1, 0, len(members))
	for _, m := range members {
		docs = append(docs, memberDoc(m, viewer, viewerManages))
	}
	return docs
}

// memberDoc is one member as viewer sees it. privileged (the viewer holds
// manage_channels, manages the channel, or is unconstrained) shows Role and
// every member's CanDecide; otherwise CanDecide is shown on the viewer's own
// row only. Via, how the membership was made (issue #3147), is shown on
// every row, agents' and guests' too, to a privileged viewer who is a person
// or unconstrained, and never to an agent, whatever its manifest grants.
func memberDoc(m store.ChannelMember, viewer *store.Principal, privileged bool) schema.ChannelMemberV1 {
	privileged = privileged || viewer == nil
	var via schema.ChannelMembershipVia
	if privileged && (viewer == nil || viewer.Kind == store.PrincipalHuman) {
		via = m.Via
	}
	// Creator is provenance, shown with Via: to a privileged person viewer
	// only, on a human row.
	creator := privileged && (viewer == nil || viewer.Kind == store.PrincipalHuman) && m.Kind == store.PrincipalHuman && m.Creator
	var canDecide, manages *bool
	var role schema.PrincipalRole
	if m.Kind == store.PrincipalHuman {
		mgr := m.Manages
		manages = &mgr
		if privileged || viewer.ID == m.PrincipalID {
			can := m.CanDecide
			canDecide = &can
		}
		if privileged && m.Guest == nil {
			role = schema.PrincipalRole(m.Role)
		}
	}
	return schema.ChannelMemberV1{
		PrincipalID:  m.PrincipalID,
		AddedBy:      m.AddedBy,
		CreatedAt:    schema.NewTimestamp(m.CreatedAt),
		Name:         m.Name,
		Kind:         schema.PrincipalKind(m.Kind),
		CanDecide:    canDecide,
		Manages:      manages,
		Role:         role,
		HistoryAfter: m.HistoryAfter,
		Guest:        m.Guest,
		// The store fills it for a human member in the avatar base set
		// only: never an agent's or a guest's (avatars.md §3.4).
		AvatarSHA256: m.AvatarSHA256,
		Via:          via,
		Creator:      creator,
		Badges:       m.Badges,
	}
}

// memberWriteAsManager decides which branch a membership write takes (design
// §7.2.1): an authenticated caller without manage_channels writes as a
// channel manager, with a manager's limits and protections, whatever its
// role; the store decides the same standing again under its write lock. A
// caller with no credential (--auth off) is unconstrained, as before.
// refused is the permission a refusal on the manager branch names: set for a
// restricted operator, empty for a member (refusedPermission). ok = false
// means a 500 was written.
func (s *Server) memberWriteAsManager(w http.ResponseWriter, r *http.Request, caller store.Principal, authed bool) (manager bool, refused schema.Permission, ok bool) {
	if !authed {
		return false, "", true
	}
	allowed, ok := s.canOrFail(w, r, caller, schema.PermManageChannels)
	if !ok || allowed {
		return false, "", ok
	}
	return true, refusedPermission(caller, schema.PermManageChannels), true
}

// handlePutChannelMember serves PUT /v1/channels/{channel}/members/{principal_id}
// (operator or channel manager, enforced by the route table; issue #790). Idempotent.
// An agent's own call (not the admin door's dispatch) is
// handleAgentAddOwnedChannelMember's.
func (s *Server) handlePutChannelMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if caller, own := ownAgentCall(r); own {
		s.handleAgentAddOwnedChannelMember(w, r, caller)
		return
	}
	principalID, ok := pathID(w, r, "principal_id", "principal")
	if !ok {
		return
	}
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		logStoreErr(ctx, "members: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	caller, authed := callerFrom(ctx)
	manager, refused, ok := s.memberWriteAsManager(w, r, caller, authed)
	if !ok {
		return
	}
	if !channelIDMatches(w, r, channel.ID) {
		return
	}
	now := s.now()
	if manager {
		if err := s.store.CheckMemberAddLimit(ctx, caller.ID, renameAttemptsPerDay, now); err != nil {
			s.writeMemberAddLimitError(w, r, err, now)
			return
		}
		err = s.store.CheckManagerAddTarget(ctx, channel.ID, caller.ID, principalID)
		if errors.Is(err, store.ErrNotAddable) || errors.Is(err, store.ErrPrincipalNotFound) {
			if rerr := s.store.RecordMemberAddRefusedFor(context.WithoutCancel(ctx), caller.ID, channel.ID, refused, renameAttemptsPerDay, now); rerr != nil {
				s.writeMemberAddLimitError(w, r, rerr, now)
				return
			}
			writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
			return
		}
		if s.writeMemberError(w, r, err) {
			return
		}
	}
	req, ok := decodeOptionalMemberBody(w, r)
	if !ok {
		return
	}
	var added bool
	if manager {
		if req.CanDecide != nil || req.Manages != nil {
			s.denyForbiddenFor(w, r, caller, "forbidden", "only an operator may set can_decide or manages", refused)
			return
		}
		added, err = s.store.PutChannelMember(ctx, auditActor(ctx), channel.ID, principalID, caller.ID, nil, nil)
		if errors.Is(err, store.ErrNotAddable) || errors.Is(err, store.ErrPrincipalNotFound) {
			if rerr := s.store.RecordMemberAddRefusedFor(context.WithoutCancel(ctx), caller.ID, channel.ID, refused, renameAttemptsPerDay, now); rerr != nil {
				s.writeMemberAddLimitError(w, r, rerr, now)
				return
			}
			writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
			return
		}
	} else {
		var addedBy int64
		if authed {
			addedBy = caller.ID
		}
		// confirm_operator_standing confirms the caller's own join of a
		// private channel on standing on a Private-profile server (issue
		// #3160); the store ignores it everywhere else.
		added, err = s.store.PutChannelMemberConfirmed(ctx, auditActor(ctx), channel.ID, principalID, addedBy, req.CanDecide, req.Manages, req.ConfirmOperatorStanding)
	}
	if s.writeMemberError(w, r, err) {
		return
	}
	// A new member's sessions join the channel's roster.
	s.events.notifyChannelRoster(channel.ID)
	// The member's own channel list changed if they were added, or if an
	// operator set manages, which the list carries (issue #1027). A PUT
	// that did neither sends them nothing.
	if added || req.Manages != nil {
		s.events.notifyChannelsChanged(principalID)
	}
	if added {
		s.directoryMembershipChanged(ctx, channel.ID, principalID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAgentAddOwnedChannelMember is PUT /v1/channels/{channel}/members/{principal_id}
// with an agent's own credential (issue #3152; ADR-010 amendment item 7): in a
// channel it created, an agent holding channels.create_owned adds an agent
// with the same sponsor. The manifest gate comes first, before anything is
// looked up (403 forbidden); the body may name neither can_decide nor
// manages; the store decides the rest in one transaction
// (store.AddAgentToOwnedChannel). A channel the agent is not in is the
// uniform 404 channel_not_found; one it is in and did not make is 403
// forbidden; every target it may not add (a person, another sponsor's
// agent, an unknown id) is the one 404 principal_not_found, counted against
// its refused adds as a manager's are (renameAttemptsPerDay). It never adds
// a person and never makes anyone a manager or a decider.
func (s *Server) handleAgentAddOwnedChannelMember(w http.ResponseWriter, r *http.Request, caller store.Principal) {
	ctx := r.Context()
	const capability = schema.CapabilityChannelsCreateOwned
	if !s.agentMemberGrantAllowed(w, r, capability) {
		return
	}
	principalID, ok := pathID(w, r, "principal_id", "principal")
	if !ok {
		return
	}
	req, ok := decodeOptionalMemberBody(w, r)
	if !ok {
		return
	}
	if req.CanDecide != nil || req.Manages != nil {
		writeError(w, http.StatusForbidden, errForbidden.Code, "an agent adds a member with neither can_decide nor manages")
		return
	}
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		logStoreErr(ctx, "members: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	now := s.now()
	if err := s.store.CheckMemberAddLimit(ctx, caller.ID, renameAttemptsPerDay, now); err != nil {
		s.writeMemberAddLimitError(w, r, err, now)
		return
	}
	// The caller's own id for the channel (issue #3736) is compared only where
	// the agent is in a channel it made: any other gets the store's refusal
	// below, which says no more of the channel than it did.
	in, err := s.store.IsChannelMember(ctx, channel.ID, caller.ID)
	owns := false
	if err == nil && in {
		owns, err = s.store.AgentOwnsChannel(ctx, channel.ID, caller.ID)
	}
	if err != nil {
		slog.ErrorContext(ctx, "members: check the agent's own channel failed", "error", err)
		writeInternalError(w)
		return
	}
	if owns && !channelIDMatches(w, r, channel.ID) {
		return
	}
	added, err := s.store.AddAgentToOwnedChannel(ctx, channel.ID, caller.ID, principalID, now)
	if s.writeAgentMemberGrantRefusal(w, r, err, caller.ID, capability, channel.ID) {
		return
	}
	if errors.Is(err, store.ErrNotAddable) || errors.Is(err, store.ErrPrincipalNotFound) {
		if rerr := s.store.RecordMemberAddRefused(context.WithoutCancel(ctx), caller.ID, channel.ID, renameAttemptsPerDay, now); rerr != nil {
			s.writeMemberAddLimitError(w, r, rerr, now)
			return
		}
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	}
	if errors.Is(err, store.ErrManagerRefused) {
		s.denyForbidden(w, r, caller, "forbidden", "an agent adds members only to a channel it created")
		return
	}
	if s.writeMemberError(w, r, err) {
		return
	}
	s.events.notifyChannelRoster(channel.ID)
	if added {
		s.events.notifyChannelsChanged(principalID)
		s.directoryMembershipChanged(ctx, channel.ID, principalID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAddChannelMemberByName serves POST /v1/channels/{channel}/members
// (operator or channel manager; issue #790, ADR-010 §3.3, #1206). It adds the
// person named by name or id only if they are not in the channel: 201 with a
// new membership (manages = 0, can_decide as an operator asked, else 0), or
// 200 with the membership as it stands, unchanged, when they are already in
// it. Unlike PUT .../members/{id}, it can never change an existing member's
// right to decide approvals.
func (s *Server) handleAddChannelMemberByName(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req schema.AddChannelMemberRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		logStoreErr(ctx, "members: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	caller, authed := callerFrom(ctx)
	manager, refused, ok := s.memberWriteAsManager(w, r, caller, authed)
	if !ok {
		return
	}
	if !channelIDMatches(w, r, channel.ID) {
		return
	}
	now := s.now()
	var addedBy int64
	if authed {
		addedBy = caller.ID
	}
	if manager {
		if req.CanDecide != nil {
			s.denyForbiddenFor(w, r, caller, "forbidden", "only an operator may set can_decide or manages", refused)
			return
		}
		if err := s.store.CheckMemberAddLimit(ctx, caller.ID, renameAttemptsPerDay, now); err != nil {
			s.writeMemberAddLimitError(w, r, err, now)
			return
		}
	}
	target := store.MemberTarget{Name: req.Name, ID: req.ID}
	member, added, err := s.store.AddChannelMemberIfAbsent(ctx, auditActor(ctx), channel.ID, addedBy, target, req.CanDecide, req.ConfirmOperatorStanding)
	if errors.Is(err, store.ErrNotAddable) || errors.Is(err, store.ErrPrincipalNotFound) {
		if manager {
			if rerr := s.store.RecordMemberAddRefusedFor(context.WithoutCancel(ctx), caller.ID, channel.ID, refused, renameAttemptsPerDay, now); rerr != nil {
				s.writeMemberAddLimitError(w, r, rerr, now)
				return
			}
		}
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	}
	if s.writeMemberError(w, r, err) {
		return
	}
	var viewer *store.Principal
	if authed {
		viewer = &caller
	}
	doc := memberDoc(s.shownMember(ctx, member), viewer, true)
	if added {
		s.events.notifyChannelRoster(channel.ID)
		s.events.notifyChannelsChanged(member.PrincipalID)
		s.directoryMembershipChanged(ctx, channel.ID, member.PrincipalID)
		writeJSON(w, http.StatusCreated, doc)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func (s *Server) writeMemberAddLimitError(w http.ResponseWriter, r *http.Request, err error, now time.Time) {
	var limited *store.RenameLimitedError
	if errors.As(err, &limited) {
		retry := max(1, int(math.Ceil(limited.Until.Sub(now).Seconds())))
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many refused member additions; try again later")
		return
	}
	slog.ErrorContext(r.Context(), "members: check add limit failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
}

// handleDeleteChannelMember serves DELETE /v1/channels/{channel}/members/{principal_id}
// (operator or channel manager; issue #790). Idempotent. After the removal
// commits, every live WebSocket subscription the principal holds on the
// channel is closed, so a message posted after the removal is never delivered
// to them.
func (s *Server) handleDeleteChannelMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principalID, ok := pathID(w, r, "principal_id", "principal")
	if !ok {
		return
	}
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		logStoreErr(ctx, "members: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if !channelIDMatches(w, r, channel.ID) {
		return
	}
	var callerID int64
	if caller, ok := callerFrom(ctx); ok {
		callerID = caller.ID
	}
	removed, err := s.store.RemoveChannelMember(ctx, auditActor(ctx), channel.ID, principalID, callerID)
	if s.writeMemberError(w, r, err) {
		return
	}
	// Always drop, even for an idempotent no-op: it is cheap and guarantees no
	// subscription outlives the principal's membership.
	s.hub.DropPrincipal(channel.ID, principalID)
	// The events sockets: theirs close, and the rest are told the roster
	// and the member list lost them (events_ws.go).
	s.events.dropPrincipal(channel.ID, principalID)
	// A sponsor's agents lose a read grant the ceiling now suspends.
	s.ceilingMoved(ctx, principalID)
	s.events.notifyChannelRoster(channel.ID)
	// Their sockets on other channels, now that the one on this channel is
	// gone, are told their channel list changed (issue #1027). A removal
	// that removed nobody sends nothing.
	if removed {
		s.events.notifyChannelsChanged(principalID)
		s.directoryMembershipChanged(ctx, channel.ID, principalID)
	}
	// Voice: close their presence sockets and remove them from the channel's
	// rooms before the response is written. It cannot fail the request;
	// the poller finds anyone it could not remove (issue #127).
	s.voiceMemberRemoved(ctx, channel.ID, principalID)
	w.WriteHeader(http.StatusNoContent)
}

// writeMemberError maps a store error from a membership write to a response.
// It reports whether it wrote one.
func (s *Server) writeMemberError(w http.ResponseWriter, r *http.Request, err error) bool {
	var room *store.TemporaryRoomError
	switch {
	case err == nil:
		return false
	case errors.As(err, &room):
		// can_decide or manages in a temporary room (issue #3234), or an add
		// a room does not allow (issue #3235): said after the actor's
		// standing is known.
		s.refuseRoom(w, r, room)
	case errors.Is(err, store.ErrRoomFull):
		writeRoomFull(w)
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
	case errors.Is(err, store.ErrOwnerProtected), errors.Is(err, store.ErrManagerRefused):
		if caller, ok := callerFrom(r.Context()); ok {
			// A manager-standing refusal names manage_channels when the
			// caller's role could hold it: a restricted operator was refused
			// operator standing (design §7.2.1, §8.5). Owner protection is
			// about the target, and names nothing.
			var perm schema.Permission
			if !errors.Is(err, store.ErrOwnerProtected) {
				perm = refusedPermission(caller, schema.PermManageChannels)
			}
			s.denyForbiddenFor(w, r, caller, "forbidden", err.Error(), perm)
		} else {
			writeError(w, http.StatusForbidden, "forbidden", err.Error())
		}
	case errors.Is(err, store.ErrOperatorJoinNeedsConfirmation):
		// The Private profile's operator-join confirmation (issue #3160):
		// said after the actor's standing is known, to someone who may
		// join the channel on it. Nothing was written.
		writeError(w, http.StatusConflict, schema.ErrorCodeOperatorJoinNeedsConfirmation,
			"this server uses the Private member profile: joining a private channel by operator standing needs confirm_operator_standing, and the channel's managers are told")
	case errors.Is(err, store.ErrChannelArchived):
		// The store's archived guard (issue #844): said after the actor's
		// standing is known, so only to someone who may see the channel.
		writeError(w, http.StatusConflict, errChannelArchived.Code, errChannelArchived.Message)
	case errors.Is(err, store.ErrManageNotAllowed):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
	case errors.Is(err, store.ErrGuestNotAllowed):
		// Issue #705, review F1: a guest is never given the right to decide or manage.
		writeError(w, http.StatusForbidden, schema.ErrorCodeGuestNotAllowed, "a guest cannot be given the right to decide approvals or manage a channel")
	case errors.Is(err, store.ErrGuestEnded):
		writeError(w, http.StatusConflict, schema.ErrorCodeGuestEnded, "the guest visit has ended")
	default:
		slog.ErrorContext(r.Context(), "members: write failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
	}
	return true
}

// maxMemberBodyBytes bounds PUT member's optional body, a three-field object.
const maxMemberBodyBytes = 1 << 10

// decodeOptionalMemberBody reads PUT member's body, which may be empty (the
// request as it has always been made) or a PutChannelMemberRequestV1 (issues
// #450, #790). It writes a 400 and returns false for anything else.
func decodeOptionalMemberBody(w http.ResponseWriter, r *http.Request) (schema.PutChannelMemberRequestV1, bool) {
	var req schema.PutChannelMemberRequestV1
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMemberBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body is too large or unreadable")
		return req, false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return req, true
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var extra any
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || decoder.Decode(&req) != nil || !errors.Is(decoder.Decode(&extra), io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be one JSON object with only can_decide, manages and confirm_operator_standing")
		return req, false
	}
	return req, true
}
