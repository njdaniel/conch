package server

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// An agent that loses voice while it is connected (Permissions V2 B4e, issue
// #3243; docs/design/permissions-v2/03-design.md §5.2; ADR-014 A4;
// docs/design/voice-control-plane.md §5).
//
// A person who loses voice is put out by name and no room is rotated. An
// agent's room is, once per loss, because being put out is nothing to a
// program: it connects again with the token it has, and LiveKit renews that
// token for as long as it is connected and lets each renewal live for ten
// minutes. Only a new room ends them all. The people in the room are moved as
// they are when somebody is removed from the channel: their clients join the
// new room by themselves.
//
// The same is done when an agent loses one of voice_listen and voice_talk.
// Writing its LiveKit permission again would disturb nobody and would be
// undone by its next connection on a token from before, which still carries
// the half it lost.
//
// Who finds the loss:
//
//   - the hook of the change, before the change is answered
//     (voiceEnforceHolders, agentVoiceMoved);
//   - each pass, for whoever LiveKit lists (voiceEntitlement, enforceAgents),
//     however the loss came about;
//   - the sweep, for a holder who is not connected (rotateInvalid).
//
// All three end in rotateInvalid, whose rule for an agent is the routes' own
// (store.AgentVoiceIn), so they cannot disagree with a route. A room is
// rotated by its id, once; the holders go with it, and the next room begins
// with none. So what LiveKit still lists of the old room, or answers late,
// rotates nothing (agentGiven has the one case where a list alone counts).

// voiceReasonNoSession is why a pass removed an agent that no session was
// issued to in the channel's present room, so that nobody is known to stand
// behind it. The other reasons that only an agent has are the store's
// (VoiceRotateAgentManifest and its two neighbours).
const voiceReasonNoSession = "no_session"

// agentEntitlement is voiceEntitlement for agent id, who is known and not
// disabled, while agents are let into voice: a member of the channel, for
// whom everything the routes ask still holds with every credential its
// sessions there were issued under.
func (s *Server) agentEntitlement(ctx context.Context, id, channelID int64) (int64, string, error) {
	member, err := s.store.IsChannelMember(ctx, channelID, id)
	switch {
	case err != nil:
		return id, "", err
	case !member:
		return id, voiceReasonNotMember, nil
	}
	v, found, err := s.store.AgentVoiceHeld(ctx, id, channelID)
	switch {
	case err != nil:
		return id, "", err
	case !found:
		return id, voiceReasonNoSession, nil
	}
	return id, v.Loss, nil
}

// agentGiven remembers which halves of voice each agent was given in each
// channel's present room: what its tokens were signed with, what conchd wrote
// to LiveKit since, and what a pass saw LiveKit list. It is what makes the
// loss of one half a loss (store.InvalidVoiceRoomsGiven). It is kept in memory
// only: after a restart the first pass fills it from LiveKit's list, and an
// agent that is not connected then is found by the pass that sees it use the
// half it lost.
//
// It holds one room per channel, the newest it was told of, since a retired
// room's holders are gone. The zero value is ready.
type agentGiven struct {
	mu    sync.Mutex
	rooms map[int64]agentGivenRoom // by channel
}

type agentGivenRoom struct {
	id int64
	// whole says this process has seen the room from its beginning, so that
	// every half anybody holds a token for is in halves.
	whole  bool
	halves map[int64]store.VoiceHalves // by agent
}

// roomLocked is the entry of room id of channelID, made if the room is newer
// than the one remembered; ok is false for an older one.
func (g *agentGiven) roomLocked(id, channelID int64) (agentGivenRoom, bool) {
	r, known := g.rooms[channelID]
	switch {
	case known && r.id > id:
		return agentGivenRoom{}, false
	case !known || r.id < id:
		r = agentGivenRoom{id: id, halves: map[int64]store.VoiceHalves{}}
		if g.rooms == nil {
			g.rooms = map[int64]agentGivenRoom{}
		}
		g.rooms[channelID] = r
	}
	return r, true
}

// begin notes that room was made by a rotation just now. A session issued in
// it meanwhile is already noted.
func (g *agentGiven) begin(room store.VoiceRoom) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r, ok := g.roomLocked(room.ID, room.ChannelID); ok {
		r.whole = true
		g.rooms[room.ChannelID] = r
	}
}

// add notes that agentID is about to be given h in room id. It is called
// before a token is signed or a permission is written, so that a loss that
// comes after finds it.
func (g *agentGiven) add(id, channelID, agentID int64, h store.VoiceHalves) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r, ok := g.roomLocked(id, channelID); ok {
		was := r.halves[agentID]
		r.halves[agentID] = store.VoiceHalves{Listen: was.Listen || h.Listen, Talk: was.Talk || h.Talk}
	}
}

// listed notes that LiveKit lists agentID in room id with h, and reports
// whether that can be: false when this process has seen the whole life of the
// room and gave no such thing in it. Such a list is wrong, and must not
// rotate the room: the next one would be as wrong, and the rotations would
// never end.
func (g *agentGiven) listed(id, channelID, agentID int64, h store.VoiceHalves) bool {
	g.mu.Lock()
	r, ok := g.roomLocked(id, channelID)
	was := r.halves[agentID]
	g.mu.Unlock()
	if ok && r.whole && ((h.Listen && !was.Listen) || (h.Talk && !was.Talk)) {
		return false
	}
	g.add(id, channelID, agentID, h)
	return true
}

// all is everything remembered, as the store takes it.
func (g *agentGiven) all() map[store.VoiceHold]store.VoiceHalves {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[store.VoiceHold]store.VoiceHalves{}
	for _, r := range g.rooms {
		for agent, h := range r.halves {
			out[store.VoiceHold{RoomID: r.id, PrincipalID: agent}] = h
		}
	}
	return out
}

// invalidVoiceRooms is Store.InvalidVoiceRooms told what agents were given.
func (s *Server) invalidVoiceRooms(ctx context.Context, now time.Time) ([]store.VoiceViolation, error) {
	return s.store.InvalidVoiceRoomsGiven(ctx, now, s.voice.given.all())
}

// agentsListed is the agents among parts, the participants a pass was listed:
// none while no agent is let into voice.
func (p *voicePoller) agentsListed(ctx context.Context, parts []livekit.Participant) ([]int64, error) {
	if !p.s.agentVoice {
		return nil, nil
	}
	ids := make([]int64, 0, len(parts))
	for _, part := range parts {
		if id, _, ok := parseVoiceParticipant(part.Identity); ok {
			ids = append(ids, id)
		}
	}
	return p.agentsAmong(ctx, ids)
}

// enforceAgents is the end of a pass over r for agents, who are the agents
// among parts, the participants LiveKit listed; lost is who the pass found not
// entitled, and has put out. If an agent was lost, or is listed with a half of
// voice it no longer holds, the holder check runs and the rooms it finds are
// rotated. A pass over a room of people asks the store whether any of them is
// an agent, and LiveKit nothing.
func (p *voicePoller) enforceAgents(ctx context.Context, r *voiceRoomState, parts []livekit.Participant, agents []int64, lost map[int64]bool) {
	if len(agents) == 0 || ctx.Err() != nil {
		return
	}
	check := false
	for _, part := range parts {
		id, _, ok := parseVoiceParticipant(part.Identity)
		switch {
		case !ok || !slices.Contains(agents, id):
			continue
		case lost[id]:
			check = true
			continue
		}
		v, found, err := p.s.store.AgentVoiceHeld(ctx, id, r.channelID)
		if err != nil {
			slog.ErrorContext(ctx, "voice: read an agent's voice grants failed; the next pass retries", "channel", r.channelID, "principal", id, "error", err)
			p.markRoom(r)
			continue
		}
		if !found || v.Loss != "" {
			// Lost since this pass asked; the next one puts it out if the
			// rotation does not.
			check = true
			p.markRoom(r)
			continue
		}
		has := store.VoiceHalves{Listen: part.CanSubscribe, Talk: part.CanPublish}
		possible := p.given.listed(r.id, r.channelID, id, has)
		switch {
		case !has.Beyond(v):
		case possible:
			check = true
		default:
			slog.WarnContext(ctx, "voice: LiveKit lists an agent with more than it was ever given in this room; removing it", "channel", r.channelID, "principal", id)
			if !p.removeObserved(ctx, r, part, id, store.VoiceRotateAgentManifest) {
				p.markRoom(r)
			}
		}
	}
	if !check {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, voiceEvictTimeout)
	defer cancel()
	rotated, err := p.rotateInvalid(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "voice: holder check after an agent's loss failed; the sweep retries", "error", err)
	}
	olds := make([]store.VoiceRoom, 0, len(rotated))
	for _, rot := range rotated {
		olds = append(olds, rot.old)
	}
	p.deleteRooms(ctx, olds)
}

// markRoom has the next pass poll r whatever its state says.
func (p *voicePoller) markRoom(r *voiceRoomState) {
	p.mu.Lock()
	r.marked = true
	p.mu.Unlock()
}

// agentVoiceMoved runs after a committed change that can take voice from an
// agent and that no other voice hook follows: its manifest, a cell of the
// permissions, somebody's role or owner mark. It is the holder check, before
// the change is answered. A change that widened something, or that has nothing
// to do with voice, finds every holder valid and does nothing. No hook that
// takes voice from a person needs it: each ends in the same check. Which
// writers call which is pinned by TestEveryWriterOfAnAgentsVoiceHasItsHook.
func (s *Server) agentVoiceMoved(ctx context.Context) {
	if !s.agentVoice {
		return
	}
	if s.lk == nil {
		s.dropAgentWatchers(context.WithoutCancel(ctx))
		return
	}
	s.voiceEnforceHolders(ctx)
}

// dropAgentWatchers closes the presence sockets of every agent that may no
// longer be in the channel's voice, and takes from an occupancy socket the
// channels its agent has no voice in, or closes it when none is left. It is
// asked with the credential each socket was opened with, as the socket's own
// interval check asks (voiceStillMember), which finds what this misses. A
// read that fails closes the socket: the agent can open another.
func (s *Server) dropAgentWatchers(ctx context.Context) {
	if !s.agentVoice {
		return
	}
	p := s.voice
	p.mu.Lock()
	var subs []*voiceSub
	var occ []*voiceOccupancySub
	var ids []int64
	for sub := range p.subs {
		subs, ids = append(subs, sub), append(ids, sub.principalID)
	}
	for sub := range p.occSubs {
		occ, ids = append(occ, sub), append(ids, sub.principalID)
	}
	p.mu.Unlock()
	agents, err := s.store.AgentsAmong(ctx, ids)
	if err != nil {
		// People are among them, and they keep theirs: the interval check
		// of each agent's socket finds it.
		slog.ErrorContext(ctx, "voice: could not tell the agents watching voice; their sockets are checked at their interval", "error", err)
		return
	}
	for _, sub := range subs {
		if !slices.Contains(agents, sub.principalID) {
			continue
		}
		v, err := s.store.AgentVoiceIn(ctx, sub.principalID, sub.channelID, sub.credentialID)
		if err != nil {
			slog.ErrorContext(ctx, "voice: read an agent's voice grants failed; closing its presence socket", "principal", sub.principalID, "error", err)
		} else if v.Loss == "" {
			continue
		}
		p.mu.Lock()
		if !sub.gone {
			p.dropLocked(sub)
		}
		p.mu.Unlock()
	}
	for _, sub := range occ {
		if !slices.Contains(agents, sub.principalID) {
			continue
		}
		left, err := s.agentVoiceChannelsWith(ctx, sub.principalID, sub.credentialID)
		if err != nil {
			slog.ErrorContext(ctx, "voice: read an agent's voice grants failed; closing its occupancy socket", "principal", sub.principalID, "error", err)
		}
		p.mu.Lock()
		if len(left) == 0 {
			p.dropOccupancyLocked(sub)
		} else {
			// The generation moves on as in occupancyChannelLost: a read
			// already in flight may be from before the loss.
			sub.channels = slices.DeleteFunc(slices.Clone(sub.channels), func(id int64) bool { return !slices.Contains(left, id) })
			sub.gen++
			wakeOccupancy(sub)
		}
		p.mu.Unlock()
	}
}

// agentVoiceChannelsWith is the channels agentID may be in voice in now with
// credential credID, none while members, or this agent, do not hold
// use_voice.
func (s *Server) agentVoiceChannelsWith(ctx context.Context, agentID, credID int64) ([]int64, error) {
	held, err := s.store.AgentMediaHeld(ctx, agentID, schema.PermUseVoice)
	if err != nil {
		return nil, err
	}
	if !held {
		return []int64{}, nil
	}
	ids, _, err := s.store.AgentVoiceChannels(ctx, agentID, credID)
	return ids, err
}

// mediaHeldBy is mediaHeld for code that has a principal's id and may have
// an agent's: whether they hold perm, one of the three permissions of voice,
// now. Permitted answers no for every agent, so an agent is then asked as the
// routes ask it.
func (s *Server) mediaHeldBy(ctx context.Context, principalID int64, perm schema.Permission) (bool, error) {
	held, err := s.store.Permitted(ctx, principalID, perm)
	if held || err != nil || !s.agentVoice {
		return held, err
	}
	return s.store.AgentMediaHeld(ctx, principalID, perm)
}

// whoamiVoice is what whoami says of the caller's voice: for a person the
// brake and use_voice in their effective permissions perms, and for an agent
// whether the voice routes would let it into some channel with the credential
// it is calling with. That is no while agentVoice is off.
func (s *Server) whoamiVoice(ctx context.Context, caller store.Principal, perms []schema.Permission) (bool, error) {
	if caller.Kind != store.PrincipalAgent {
		return voiceAllowed(caller) && slices.Contains(perms, schema.PermUseVoice), nil
	}
	credID, ok := credentialIDFrom(ctx)
	if !s.agentVoice || !ok {
		return false, nil
	}
	ids, err := s.agentVoiceChannelsWith(ctx, caller.ID, credID)
	return len(ids) != 0, err
}
