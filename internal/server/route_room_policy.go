package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The declared temporary-room policy (Permissions V2 B3c, issue #3232;
// docs/design/permissions-v2/03-design.md §6.8 and §6.9). A temporary room is
// stored as a channel row, so every route that takes a channel could reach
// one. Each such route states in the route table what it does with a room,
// beside its agent and break-glass decisions. New refuses to build a server
// with a route that names a channel in its path and has no decision
// (mustDeclareRoomPolicy), and TestRouteTable fails any route that neither
// has one nor is listed there as naming no channel.
//
// The server makes no room yet (temporaryRoomCreationReady), so no refusal
// here is reachable outside tests.

// roomPolicyKind is a route's decision for a temporary room.
type roomPolicyKind int

const (
	// roomUndeclared: no decision. Right only for a route that takes no
	// channel, or reaches one only through another id (a run, a file), which
	// TestRouteTable lists by name.
	roomUndeclared roomPolicyKind = iota
	// roomAllowed: the route works on a room as on any channel, through its
	// ordinary checks.
	roomAllowed
	// roomPath: the route is allowed on a room only through the room's own
	// checks (03 §6.3 to §6.5). The table lets the request through, and the
	// handler and the store make those checks: the owner's standing and what
	// it may do is issue #3234's; joining, adding, bans and the settings are
	// issue #3235's (store/temporary_room_access.go).
	roomPath
	// roomRefused: the table refuses the route on a room, with 409
	// temporary_room_not_allowed before the handler, audited as
	// access_denied. A route on which the design is silent is refused: a
	// refusal can be loosened later, with a test.
	roomRefused
	// roomInRequest: the route takes its channel in the request body, or
	// writes one from a stored request (applying a scope request, redeeming a
	// member link), neither of which the table reads, so the table refuses
	// nothing. The handler or the store decides about a room (03 §6.9,
	// "Explicit refusals"): issue #3234 wrote the approval channels', issue
	// #3235 the rest, and issue #3249 a run's (createRun) and an upload's by a
	// tool (decideAgentUpload), since the MCP tools do not pass the table. The
	// other tools do on a room what their routes do: messages and reactions go
	// through the ordinary checks, and an approval is refused by the store.
	roomInRequest
)

// roomQuery is how a roomRefused route with no channel in its path names one:
// in the query parameter "channel", by name or by id.
type roomQuery int

const (
	// roomNotInQuery: the channel is in the route's path.
	roomNotInQuery roomQuery = iota
	roomQueryName
	roomQueryID
)

// roomPolicy is a route's temporary-room decision. message and query are set
// only when kind is roomRefused; oversight, lobbyManagers and ownerlessLobby
// only when it is roomPath.
type roomPolicy struct {
	kind    roomPolicyKind
	message string
	query   roomQuery
	// oversight: the room's checks must admit only the room's oversight, a
	// holder of manage_channels or a manager of its lobby, and never the
	// room's owner (roomsByOversight).
	oversight bool
	// lobbyManagers: an accessChannelManager route that admits, on a room, a
	// manager of the room's lobby besides the room's own managers
	// (roomsByPathOrLobby). It reaches nothing but the route's own act.
	lobbyManagers bool
	// ownerlessLobby: as lobbyManagers, but only while the room has no owner
	// (roomsByPathOrOwnerlessLobby).
	ownerlessLobby bool
}

// admitsLobbyManagers reports whether the policy lets a manager of the lobby of
// room, a channel, through the accessChannelManager class. The handler and the
// store decide for themselves; a channel that is no room has no such lobby.
func (p roomPolicy) admitsLobbyManagers(room store.Channel) bool {
	return p.lobbyManagers || p.oversight || p.ownerlessLobby && room.RoomOwnerID == 0 && !room.Archived()
}

// The temporary-room policies of the route table.
var (
	roomsAllowed   = roomPolicy{kind: roomAllowed}
	roomsByPath    = roomPolicy{kind: roomPath}
	roomsInRequest = roomPolicy{kind: roomInRequest}
	// roomsByOversight: the policy the route that changes a room's owner
	// must declare (03 §6.5, "Transfer"; issue #3237). Its request names a
	// principal the client chooses, so in its write transaction the store
	// must check both that the caller holds manage_channels or manages the
	// lobby, and that the principal named is an eligible participant of the
	// room now (ReassignTemporaryRoom).
	roomsByOversight = roomPolicy{kind: roomPath, oversight: true}

	// roomsByPathOrLobby: stopping someone's voice or ending the room, which
	// a manager of the room's lobby may do without being in it (03 §6.7).
	roomsByPathOrLobby = roomPolicy{kind: roomPath, lobbyManagers: true}
	// roomsByPathOrOwnerlessLobby: roomsByPath, and in a room without an owner
	// the managers of its lobby manage it (ADR-014 A3; issue #3237). It is on
	// the routes that manage a room and not on the ones that let anyone in: a
	// lobby's manager gets no read of an invite-only room by it (03 §6.7), and
	// the store refuses them the one change that would (UpdateTemporaryRoom).
	roomsByPathOrOwnerlessLobby = roomPolicy{kind: roomPath, ownerlessLobby: true}

	roomsRefused = roomPolicy{kind: roomRefused, message: "this cannot be done in a temporary room"}
	// roomsRefusedQuery and roomsRefusedQueryID: roomsRefused for a route
	// that names its channel in the query, by name or by id.
	roomsRefusedQuery   = roomPolicy{kind: roomRefused, message: roomsRefused.message, query: roomQueryName}
	roomsRefusedQueryID = roomPolicy{kind: roomRefused, message: roomsRefused.message, query: roomQueryID}
	// roomsRefusedJoin: a room is joined by its own route only, which
	// applies the lobby's bans, the capacity and use_voice (03 §6.9).
	roomsRefusedJoin = roomPolicy{kind: roomRefused, message: "a temporary room cannot be joined as an ordinary channel"}
	// roomsRefusedNets: a room has no nets (03 §6.5).
	roomsRefusedNets = roomPolicy{kind: roomRefused, message: "a temporary room cannot have nets"}
)

// room sets rt's temporary-room decision, after policy's.
func (rt route) room(p roomPolicy) route {
	rt.roomPolicy = p
	return rt
}

// channelParam is where a route's request names its channel.
type channelParam struct {
	name  string // the path wildcard or the query parameter
	query bool
	byID  bool // by id, not by name
}

// pathChannelParam returns the wildcard of pattern that names a channel, if
// it has one: the segment after channels/, or after temporary-rooms/, a room
// being a channel. {channel} and {lobby} are names; any other is an id.
func pathChannelParam(pattern string) (channelParam, bool) {
	segments := strings.Split(pattern, "/")
	for i := 1; i < len(segments); i++ {
		if segments[i-1] != "channels" && segments[i-1] != "temporary-rooms" {
			continue
		}
		name, ok := strings.CutPrefix(segments[i], "{")
		if !ok {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		return channelParam{name: name, byID: name != "channel" && name != "lobby"}, true
	}
	return channelParam{}, false
}

// refusedChannelParam is where a roomRefused route's request names the
// channel: its path or, as declared, its query.
func refusedChannelParam(rt route) (channelParam, bool) {
	p, inPath := pathChannelParam(rt.pattern)
	switch {
	case inPath:
		return p, rt.roomPolicy.query == roomNotInQuery
	case rt.roomPolicy.query == roomNotInQuery:
		return channelParam{}, false
	default:
		return channelParam{name: "channel", query: true, byID: rt.roomPolicy.query == roomQueryID}, true
	}
}

// isRoomOwnerRoute reports whether pattern is a route on a temporary room's
// owner (PUT /v1/temporary-rooms/{id}/owner, issue #3237).
func isRoomOwnerRoute(pattern string) bool {
	return strings.Contains(pattern, "/temporary-rooms/{") && strings.HasSuffix(pattern, "/owner")
}

// mustDeclareRoomPolicy panics on a route whose temporary-room decision is
// missing or cannot be carried out, as mustDeclarePolicy, which calls it,
// does for the other two decisions.
func mustDeclareRoomPolicy(rt route) {
	_, inPath := pathChannelParam(rt.pattern)
	if inPath && rt.roomPolicy.kind == roomUndeclared {
		panic(fmt.Sprintf("server: route %q takes a channel and declares no temporary-room policy (route_room_policy.go)", rt.pattern))
	}
	if inPath && rt.roomPolicy.kind == roomInRequest {
		panic(fmt.Sprintf("server: route %q takes its channel in its path, so its temporary-room policy cannot be left to the request body (route_room_policy.go)", rt.pattern))
	}
	if rt.roomPolicy.kind == roomRefused {
		if _, ok := refusedChannelParam(rt); !ok {
			panic(fmt.Sprintf("server: route %q refuses temporary rooms, but the table cannot tell where it names its channel (route_room_policy.go)", rt.pattern))
		}
	}
	if isRoomOwnerRoute(rt.pattern) && rt.roomPolicy != roomsByOversight {
		panic(fmt.Sprintf("server: route %q changes a temporary room's owner, so it must declare roomsByOversight and make its checks (route_room_policy.go)", rt.pattern))
	}
}

// channelIsTemporaryRoom reports whether ch is a temporary room: the
// channels table's temporary column (issue #3233), read with the channel. A
// row whose column cannot be read is an error of that read, which
// refuseTemporaryRoom answers with a 500 and never with the handler.
func channelIsTemporaryRoom(ch store.Channel) bool { return ch.Temporary }

// applyRoomPolicy is rt's handler with its temporary-room decision applied.
// guard puts it innermost, so a caller the agent decision, the class or the
// recent-auth gate refuses is refused by those first, and it applies in every
// auth mode. It is the one place a route's refusal of rooms is applied.
func (s *Server) applyRoomPolicy(rt route) http.Handler {
	switch rt.roomPolicy.kind {
	case roomAllowed, roomPath, roomInRequest:
		return rt.handler
	case roomRefused:
		return s.refuseTemporaryRoom(rt)
	case roomUndeclared:
		if _, inPath := pathChannelParam(rt.pattern); !inPath {
			return rt.handler
		}
	}
	// No decision, or an unknown one, is a wiring bug that New refuses: it
	// fails closed.
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeInternalError(w) })
}

// refuseTemporaryRoom answers 409 temporary_room_not_allowed when the
// request's channel is a temporary room, and otherwise serves rt's handler
// with the request as it came. A channel that is not named, not well formed
// or not found is the handler's to answer; a store failure is 500 here.
//
// The refusal says that the room exists, so it is given only to a caller who
// may know that (mayKnowRoom). For anyone else the handler runs on a channel
// that does not exist, so its answer is exactly the one for a name nobody
// uses, and the request cannot reach the room. The one exception is a route
// that names the channel by id in its query (GET /v1/permissions/why): it
// changes nothing, already says the same of a channel the caller is not in as
// of none, and repeats the id in its answer, so a substitute would show.
//
// The handler finds the channel again for itself. A write whose refusal must
// hold against a room made or renamed in between has the store's own check
// as well, in its transaction (refuseRoomTx, issue #3235).
func (s *Server) refuseTemporaryRoom(rt route) http.Handler {
	param, ok := refusedChannelParam(rt)
	if !ok {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeInternalError(w) })
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		channel, err := s.channelNamedBy(r, param)
		if errors.Is(err, store.ErrNotFound) {
			rt.handler.ServeHTTP(w, r)
			return
		}
		if err != nil {
			logStoreErr(ctx, "temporary rooms: find channel failed", err)
			writeInternalError(w)
			return
		}
		if !s.isTemporaryRoom(channel) {
			rt.handler.ServeHTTP(w, r)
			return
		}
		known, ok := s.mayKnowRoom(w, r, channel)
		if !ok {
			return
		}
		if !known {
			if !param.query || !param.byID {
				r = withoutChannel(r, param)
			}
			rt.handler.ServeHTTP(w, r)
			return
		}
		s.auditRoomRefusal(ctx, routeSubject(r), channel.ID)
		writeError(w, http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed, rt.roomPolicy.message)
	})
}

// channelNamedBy finds the channel r names at param. A channel that is not
// named, or is named by something that is not an id, is store.ErrNotFound.
func (s *Server) channelNamedBy(r *http.Request, param channelParam) (store.Channel, error) {
	raw := r.PathValue(param.name)
	if param.query {
		raw = r.URL.Query().Get(param.name)
	}
	if raw == "" {
		return store.Channel{}, store.ErrNotFound
	}
	if !param.byID {
		return s.store.ChannelByName(r.Context(), raw)
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return store.Channel{}, store.ErrNotFound
	}
	return s.store.ChannelByID(r.Context(), id)
}

// noChannelName is a name no channel has: schema.ValidateDisplayName refuses
// control characters.
const noChannelName = "\x00"

// withoutChannel returns r naming, at param, a channel that does not exist.
func withoutChannel(r *http.Request, param channelParam) *http.Request {
	value := noChannelName
	if param.byID {
		value = strconv.FormatInt(math.MaxInt64, 10)
	}
	// Clone copies the path values and the URL, so r keeps its own.
	r = r.Clone(r.Context())
	if !param.query {
		r.SetPathValue(param.name, value)
		return r
	}
	query := r.URL.Query()
	query.Set(param.name, value)
	r.URL.RawQuery = query.Encode()
	return r
}

// mayKnowRoom reports whether the caller may learn that room exists: anyone
// with authentication off, a holder of manage_channels, a member of the room
// and, while it is live and member-visible (a public channel), any person of
// the community. An agent or a guest that is not in it may not: neither
// reads the channel directory by right. When the reads fail it writes the
// 500 and ok is false.
func (s *Server) mayKnowRoom(w http.ResponseWriter, r *http.Request, room store.Channel) (known, ok bool) {
	caller, authed := callerFrom(r.Context())
	if !authed {
		return true, true
	}
	if room.Visibility == schema.ChannelPublic && !room.Archived() && caller.Kind == store.PrincipalHuman && !caller.IsGuest() {
		return true, true
	}
	seesAll, ok := s.canOrFail(w, r, caller, schema.PermManageChannels)
	if !ok || seesAll {
		return seesAll, ok
	}
	member, err := s.store.IsChannelMember(r.Context(), room.ID, caller.ID)
	if err != nil {
		logStoreErr(r.Context(), "temporary rooms: check membership failed", err)
		writeInternalError(w)
		return false, false
	}
	return member, true
}

// auditRoomRefusal writes the access_denied row of a refusal by the table's
// temporary-room policy, in the form auditAgentDenial gives an agent's, for
// any caller. Repeats are thinned out as every access_denied is (issue #80).
func (s *Server) auditRoomRefusal(ctx context.Context, subject string, roomID int64) {
	detail := fmt.Sprintf("capability=n/a target=channel:%d reason=%s", roomID, schema.ErrorCodeTemporaryRoomNotAllowed)
	if caller, ok := callerFrom(ctx); ok {
		s.auditDenied(ctx, caller, subject, detail)
		return
	}
	if write, count := s.denials.admit(0, subject+"|"+detail, s.now()); write {
		s.auditDoor(ctx, inviteAnonymousAuditActor, "access_denied", subject, denialDetail(detail, count))
	}
}
