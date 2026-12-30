package server

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
)

// What the audit log says of an agent in voice (Permissions V2 B4h, issue
// #3246; docs/design/permissions-v2/03-design.md §5.2, "Audit: actual media
// joins and leaves"; docs/design/voice-control-plane.md §15).
//
// The rows come from the passes, as a person's do. A person's are read off
// what presence shows, and an agent's are not: the poller keeps an account of
// the connection the log has each agent by (agentStay), and a pass compares it
// with what LiveKit lists. An agent with no open stay that is listed has
// joined, one that is no longer listed has left, and one listed by another
// connection has done both. So these are recorded as they are, although
// presence says otherwise or nothing:
//
//   - an agent that has to go and that LiveKit did not remove, or that is in a
//     room which was rotated and could not be deleted. Presence stops showing
//     it at once, as it does a person; in the log it stays until it is gone;
//   - the agent's viewer and its own connection, one after the other. Presence
//     has the same agent there all the time;
//   - an agent that was there before this process started. The stay is then
//     read from the log.
//
// A token that is never used writes nothing.
//
// The time in these rows is only ever LiveKit's. One it did not give is
// "unknown", which equals nothing, itself included; conchd's clock never
// stands in for it. Nothing here puts times in an order: the one rule for that
// is the store's, for who gets a temporary room (issue #3237).
//
// A row that cannot be written is kept and written later (writeStay). No row
// carries a token, the API secret or the room name.

// agentVoiceAuditBound is what the rows about agents in voice cannot show, in
// the words the manual uses ("Agents in voice" in its audit section; a test
// compares them). It belongs in the help of the permission audit view too,
// which is schema.PermissionAuditAgentsHelp, once an agent can be in voice;
// TestAgentVoiceAuditBoundIsStated asks for it there from then on. Until then
// that help would describe rows nobody can have.
const agentVoiceAuditBound = "Rows about an agent in voice are what the server saw when it looked at the room. " +
	"A connection shorter than the time between two looks (up to 1.5 seconds) may be missing, " +
	"nothing is seen while LiveKit cannot be reached, " +
	"and when an agent left while the server was down is not known. " +
	"A row that cannot be written is tried again while the server runs, up to 100 for each agent in a channel; " +
	"older ones are then only in the server's own log."

// openJoinsWithin is how many of the newest rows of the audit log are read at
// a start to find the agents it has in voice. No index leads to them, and a
// log may hold years.
const openJoinsWithin = 200_000

// openJoinsTries is how often that read is tried before the server gives up on
// it until it is started again (readOpenJoins).
const openJoinsTries = 4

// agentRowsKept is how many rows of one agent in one channel wait to be
// written when the log cannot be written to. agentVoiceAuditBound names it.
const agentRowsKept = 100

// voiceLeftUnobserved ends the detail of the voice_left of an agent that the
// log had in voice before a restart and whose connection was not there after
// it. The row's time is that of the pass which found that out.
const voiceLeftUnobserved = " reason=unobserved_restart"

// joinedAtLayout is LiveKit's time in a row, as fine as LiveKit gives it.
const joinedAtLayout = "2006-01-02T15:04:05.000Z07:00"

// voicePlace is one principal in the voice of one channel.
type voicePlace struct{ channelID, principalID int64 }

// agentConn is one connection of an agent, as a voice_joined row names it.
type agentConn struct {
	identity string
	// joinedAt is zero when LiveKit gave no time.
	joinedAt time.Time
}

// is reports whether part is that connection: the same identity, with the same
// time from LiveKit. Without a time on either side nothing says it is.
func (c agentConn) is(part livekit.Participant) bool {
	return part.Identity == c.identity && !c.joinedAt.IsZero() && part.JoinedAt.Equal(c.joinedAt)
}

// detail is the part of an agent's voice_joined row that names the connection:
// LiveKit's time for it, and whether it is the agent's viewer.
func (c agentConn) detail() string {
	at := "unknown"
	if !c.joinedAt.IsZero() {
		at = c.joinedAt.UTC().Format(joinedAtLayout)
	}
	detail := store.VoiceJoinedAtKey + at
	if _, role, _ := parseVoiceParticipant(c.identity); role == voiceRoleView {
		detail += " participant=" + voiceRoleView.label()
	}
	return detail
}

// parseAgentConn reads back what detail wrote for principalID.
func parseAgentConn(principalID int64, detail string) agentConn {
	role := voiceRolePerson
	var at time.Time
	for _, field := range strings.Fields(detail) {
		switch key, value, _ := strings.Cut(field, "="); key {
		case "participant":
			if value == voiceRoleView.label() {
				role = voiceRoleView
			}
		case strings.Trim(store.VoiceJoinedAtKey, " ="):
			at, _ = time.Parse(joinedAtLayout, value) // zero for "unknown"
		}
	}
	return agentConn{identity: voiceParticipantIdentity(principalID, role), joinedAt: at}
}

// agentStay is an agent the log has in the voice of a channel: a voice_joined
// without its voice_left, written or waiting to be.
type agentStay struct {
	agentConn
	// roomID is the room a pass saw the connection in. 0 is a stay from the
	// log, which no pass of this process has seen.
	roomID int64
	// retired is that room's name once it was rotated away. It never leaves
	// memory.
	retired string
}

// goesOn reports whether part, listed in room roomID, is the connection of the
// stay. One this process has seen is another only if LiveKit gives both a time
// and they differ, as for a person; one from the log has to be shown to be the
// same.
func (s agentStay) goesOn(roomID int64, part livekit.Participant) bool {
	if s.roomID == 0 {
		return s.is(part)
	}
	return s.roomID == roomID && s.identity == part.Identity &&
		(s.joinedAt.IsZero() || part.JoinedAt.IsZero() || s.joinedAt.Equal(part.JoinedAt))
}

// agentListed is an agent a pass found in the room: the connection that stands
// for it, its own or else its viewer's, and for a connection the log does not
// have yet, the end of its voice_joined row (agentIssuer).
type agentListed struct {
	part   livekit.Participant
	issuer string
}

// stayRow is the voice_joined or voice_left of an agent: a person's row, and
// more behind it.
func stayRow(action string, place voicePlace, more string) voiceEvent {
	return voiceEvent{
		actor: "principal:" + strconv.FormatInt(place.principalID, 10), action: action, channelID: place.channelID,
		detail: "channel=" + strconv.FormatInt(place.channelID, 10) + " audience=channel source=observed" + more, agentID: place.principalID,
	}
}

// openJoinsRead is how far readOpenJoins has come.
type openJoinsRead struct {
	done  bool
	tried int
	again time.Time
}

// readOpenJoins reads, once in this process, which agents the audit log has in
// voice. It runs before the first sweep asks LiveKit anything, so before any
// pass has written a row. If it has to be tried again it returns when.
//
// If the log cannot be read, the passes go on without: an agent that is still
// connected then gets a second voice_joined, with the same joined_at. The
// alternative is an agent in the room that neither the log nor anybody in it
// is told about.
//
// The read holds up the poller, which looks after people too, for as long as
// hookReadTimeout. So it is tried again after 1, 5 and 25 seconds, and then
// not any more: it only tidies the log, and the next start reads it again.
func (p *voicePoller) readOpenJoins(ctx context.Context) time.Time {
	if p.joins.done || !p.s.agentVoice {
		return time.Time{}
	}
	if p.now().Before(p.joins.again) {
		return p.joins.again
	}
	ctx, cancel := context.WithTimeout(ctx, p.hookReadTimeout)
	defer cancel()
	open, err := p.openVoiceJoins(ctx, openJoinsWithin)
	if err != nil {
		p.joins.tried++
		if p.joins.tried == openJoinsTries {
			p.joins.done = true
			slog.ErrorContext(ctx, "voice: gave up reading which agents the audit log has in voice; one that left while the server was down stays in voice in the log until the next start", "tries", p.joins.tried, "error", err)
			return time.Time{}
		}
		wait := auditBackoff(p.joins.tried)
		p.joins.again = p.now().Add(wait)
		slog.ErrorContext(ctx, "voice: could not read which agents the audit log has in voice; trying again", "after", wait, "error", err)
		return p.joins.again
	}
	p.joins.done = true
	p.unwritten.order.Lock()
	defer p.unwritten.order.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, j := range open {
		place := voicePlace{j.ChannelID, j.PrincipalID}
		// Passes that went on without the log know better.
		if _, seen := p.stays[place]; !seen && p.unwritten.count(stayRow("", place, "")) == 0 {
			p.stays[place] = agentStay{agentConn: parseAgentConn(j.PrincipalID, j.Detail)}
		}
	}
	return time.Time{}
}

// auditBackoff is how long to leave the audit log alone after tried failures
// in a row: 1, 5 and 25 seconds, then the time between two sweeps. A database
// that is locked holds every try up, and the poller with it, for as long as
// SQLite waits for the lock.
func auditBackoff(tried int) time.Duration {
	wait := voiceSweepRetry
	for range min(tried, 4) - 1 {
		wait *= 5
	}
	return min(wait, voiceSweepInterval)
}

// hasStayLocked reports whether the log has an agent in channelID's voice. The
// caller holds p.mu.
func (p *voicePoller) hasStayLocked(channelID int64) bool {
	for place := range p.stays {
		if place.channelID == channelID {
			return true
		}
	}
	return false
}

// agentsInRoom is every agent a pass over r found in the room: among seen, the
// people and agents it found entitled, and among stuck, whom it could not
// remove. The store is asked who stands behind an agent only for a connection
// the log does not have yet.
//
// unknown says that the pass could not tell agents from people. Whoever the
// poller does not know is then asked about alone, and one whose kind cannot be
// read is put in undecided and taken out of seen: a row that calls an agent a
// person would stay in the log.
func (p *voicePoller) agentsInRoom(ctx context.Context, r *voiceRoomState, seen map[int64]livekit.Participant, stuck []livekit.Participant, agents []int64, unknown bool, undecided map[int64]struct{}) map[int64]agentListed {
	if len(agents) == 0 && !unknown {
		return nil
	}
	in := maps.Clone(seen)
	for _, part := range stuck {
		pid, role, ok := parseVoiceParticipant(part.Identity)
		if _, other := in[pid]; ok && (role == voiceRolePerson || role == voiceRoleView && !other) {
			in[pid] = part
		}
	}
	out := make(map[int64]agentListed)
	for pid, part := range in {
		p.mu.Lock()
		stay, recorded := p.stays[voicePlace{r.channelID, pid}]
		was, shown := r.participants[pid]
		p.mu.Unlock()
		agent := recorded || was.agent || slices.Contains(agents, pid)
		if unknown && !agent && !shown {
			who, err := p.s.store.PrincipalByID(ctx, pid)
			if err != nil {
				slog.ErrorContext(ctx, "voice: could not tell whether a newcomer is an agent; the next pass retries", "channel", r.channelID, "principal", pid, "error", err)
				undecided[pid] = struct{}{}
				delete(seen, pid)
				continue
			}
			agent = who.Kind == store.PrincipalAgent
		}
		if !agent {
			continue
		}
		l := agentListed{part: part}
		if !recorded || !stay.goesOn(r.id, part) {
			l.issuer = p.agentIssuer(ctx, r, pid)
		}
		out[pid] = l
	}
	return out
}

// agentIssuer is " issuer=<id>" for each principal who stands behind the
// sessions of agentID in r and is not the agent, as voice_session_issued names
// one, or nothing. When the store cannot say, the row is written all the same.
func (p *voicePoller) agentIssuer(ctx context.Context, r *voiceRoomState, agentID int64) string {
	ids, err := p.voiceIssuers(ctx, agentID, r.id)
	if err != nil {
		slog.ErrorContext(ctx, "voice: could not read who stands behind an agent in voice", "channel", r.channelID, "principal", agentID, "error", err)
		return " issuer=unknown"
	}
	out := ""
	for _, id := range ids {
		out += voiceIssue{issuer: id}.issuedBy()
	}
	return out
}

// passStaysLocked brings the stays in r's channel in line with what a pass
// over r found, and returns the rows that follow, by agent. Every agent the
// pass or presence (old) knows of has an entry, if only an empty one.
//
// Nothing is concluded about an agent in keep, about whom the pass could not
// decide, or in gone, which was removed after the pass asked LiveKit; nor from
// its absence here while the log has it in another room, one that was rotated
// away. The caller holds p.mu, and unwritten.order until the rows are written;
// LiveKit has answered for r.
func (p *voicePoller) passStaysLocked(r *voiceRoomState, old map[int64]voiceSeen, fold voiceFold, keep map[int64]struct{}, gone map[int64]bool) map[int64][]voiceEvent {
	rows := make(map[int64][]voiceEvent)
	for pid, o := range old {
		if o.agent {
			rows[pid] = nil
		}
	}
	for pid := range fold.agents {
		rows[pid] = nil
	}
	for place := range p.stays {
		if place.channelID == r.channelID {
			rows[place.principalID] = nil
		}
	}
	for pid := range rows {
		if _, undecided := keep[pid]; undecided || gone[pid] {
			continue
		}
		place := voicePlace{r.channelID, pid}
		now, here := fold.agents[pid]
		stay, open := p.stays[place]
		switch {
		case open && stay.roomID > r.id, open && !here && stay.roomID != 0 && stay.roomID != r.id:
			continue
		case open && here && stay.goesOn(r.id, now.part):
			stay.roomID = r.id
			if stay.joinedAt.IsZero() {
				stay.joinedAt = now.part.JoinedAt
			}
			p.stays[place] = stay
			continue
		}
		if open {
			more := ""
			if stay.roomID == 0 && !slices.ContainsFunc(fold.listed, stay.is) {
				more = voiceLeftUnobserved
			}
			rows[pid] = append(rows[pid], stayRow(store.AuditVoiceLeft, place, more))
			delete(p.stays, place)
		}
		if here {
			conn := agentConn{identity: now.part.Identity, joinedAt: now.part.JoinedAt}
			rows[pid] = append(rows[pid], stayRow(store.AuditVoiceJoined, place, conn.detail()+now.issuer))
			p.stays[place] = agentStay{agentConn: conn, roomID: r.id}
		}
	}
	return rows
}

// stayIn is the open stay of principalID in room, or nil.
func (p *voicePoller) stayIn(room store.VoiceRoom, principalID int64) *agentStay {
	p.mu.Lock()
	defer p.mu.Unlock()
	if stay, ok := p.stays[voicePlace{room.ChannelID, principalID}]; ok && stay.roomID == room.ID {
		return &stay
	}
	return nil
}

// closeEvictedStay is the voice_left of an agent a hook asked LiveKit to
// remove from room, when all of it was removed. was is the stay from before
// the call: one a pass has begun or closed since is not this one's to close.
// If LiveKit refused, the stay is left open and the room polled. The caller
// holds unwritten.order until the row is written.
func (p *voicePoller) closeEvictedStay(room store.VoiceRoom, principalID int64, was *agentStay, removed bool) []voiceEvent {
	if was == nil {
		return nil
	}
	place := voicePlace{room.ChannelID, principalID}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !removed {
		if r := p.rooms[room.RoomName]; r != nil {
			r.marked = true
		}
		return nil
	}
	if p.stays[place] != *was {
		return nil
	}
	delete(p.stays, place)
	return []voiceEvent{stayRow(store.AuditVoiceLeft, place, "")}
}

// retireStaysLocked notes that r was rotated away. Its agents have left when
// LiveKit has deleted it, not before: until then they are connected to it, on
// a token that a rotation is there to end. The caller holds p.mu.
func (p *voicePoller) retireStaysLocked(r *voiceRoomState) {
	for place, stay := range p.stays {
		if place.channelID == r.channelID && stay.roomID == r.id {
			stay.retired = r.name
			p.stays[place] = stay
		}
	}
}

// closeStaysOf writes that the agents of the retired room name have left:
// LiveKit does not have it any more.
func (p *voicePoller) closeStaysOf(ctx context.Context, name string) {
	p.closeStays(ctx, func(_ voicePlace, stay agentStay) (string, bool) { return "", stay.retired == name })
}

// closeUnpolledStays writes, for a sweep that LiveKit answered with the rooms
// inLiveKit, that agents have left whom no pass can look for: those of a
// retired room LiveKit does not have, and those the log had in a channel that
// has no room among stored.
func (p *voicePoller) closeUnpolledStays(ctx context.Context, stored []store.VoiceRoom, inLiveKit map[string]struct{}) {
	p.closeStays(ctx, func(place voicePlace, stay agentStay) (string, bool) {
		if stay.roomID != 0 {
			_, listed := inLiveKit[stay.retired]
			return "", stay.retired != "" && !listed
		}
		return voiceLeftUnobserved, !slices.ContainsFunc(stored, func(r store.VoiceRoom) bool {
			return r.NetID == 0 && r.ChannelID == place.channelID
		})
	})
}

// closeStays writes a voice_left, ending in more, for every stay that left
// says is over.
func (p *voicePoller) closeStays(ctx context.Context, left func(voicePlace, agentStay) (more string, over bool)) {
	// Nearly always none is, and then nobody waits for unwritten.order: the
	// hooks that rotate a room of people come here too.
	p.mu.Lock()
	some := false
	for place, stay := range p.stays {
		if _, over := left(place, stay); over {
			some = true
			break
		}
	}
	p.mu.Unlock()
	if !some {
		return
	}
	var events []voiceEvent
	p.unwritten.order.Lock()
	defer p.unwritten.order.Unlock()
	p.mu.Lock()
	for place, stay := range p.stays {
		if more, over := left(place, stay); over {
			delete(p.stays, place)
			events = append(events, stayRow(store.AuditVoiceLeft, place, more))
		}
	}
	p.mu.Unlock()
	p.writeEvents(ctx, events...)
}

// agentRows is the rows about joins and leaves of agents that wait to be
// written because the log could not be written to, in the order they happened.
//
// Whoever opens or closes a stay holds order from before the change until its
// row is written or waits, so that the rows of one agent are in the order of
// its stays, whether a pass, a hook or the sweep wrote them. It is taken after
// a room's order and before voicePoller.mu, and held across no LiveKit call.
//
// It is one lock for all rooms, because an agent's stay moves from a rotated
// room to the next. The cost: passes over rooms with agents in them wait for
// each other's rows up to the last join or leave of an agent, and a hook that
// removes an agent waits for those. On a locked database that can be some
// seconds. Rooms without agents never take it (holdStays).
type agentRows struct {
	order   sync.Mutex
	waiting []voiceEvent
	// tried is how many writes of waiting rows have failed in a row.
	tried int
}

// holdStays takes unwritten.order for a pass over r that found fold, if the
// pass can open or close a stay: it found an agent, or the log has one in the
// channel. It returns what lets go of it, which may be called twice. The
// caller holds r.order, and not p.mu.
func (p *voicePoller) holdStays(r *voiceRoomState, fold voiceFold) (release func()) {
	p.mu.Lock()
	concerned := len(fold.agents) != 0 || p.hasStayLocked(r.channelID)
	p.mu.Unlock()
	if !concerned {
		return func() {}
	}
	p.unwritten.order.Lock()
	return sync.OnceFunc(p.unwritten.order.Unlock)
}

// lastStay is the number of events up to and with the last join or leave of an
// agent.
func lastStay(events []voiceEvent) int {
	for i := len(events); i > 0; i-- {
		if events[i-1].agentID != 0 {
			return i
		}
	}
	return 0
}

// count is how many rows of e's agent in e's channel wait. The caller holds
// order.
func (q *agentRows) count(e voiceEvent) int {
	n := 0
	for _, w := range q.waiting {
		if w.actor == e.actor && w.channelID == e.channelID {
			n++
		}
	}
	return n
}

// writeStay writes the voice_joined or voice_left of an agent. The stay it
// opens or closes is written once, so a lost row would hide the agent for as
// long as it stays, and one that cannot be written, or whose agent has a row
// waiting in that channel, waits for a later pass (writeWaiting). It then
// carries the time it was first to be written at, which is when the server saw
// what it says, and the agent's sponsor of that moment: the order of the log is
// that of writing, as for a transmission (Store.AppendAuditEventAt).
//
// At most agentRowsKept rows of an agent in a channel wait. Beyond that the
// oldest is dropped, so that the last one still says whether the agent is
// there. Every row that waits and every one dropped is in the server's log.
// The caller holds unwritten.order.
func (p *voicePoller) writeStay(ctx context.Context, e voiceEvent) {
	q := &p.unwritten
	n := q.count(e)
	var err error
	if n == 0 {
		if err = p.writeEvent(ctx, e); err == nil {
			return
		}
	}
	e.at = p.now()
	var sponsorErr error
	if e.sponsorID, _, sponsorErr = p.s.store.AgentSponsor(ctx, e.agentID); sponsorErr != nil {
		slog.WarnContext(ctx, "voice: could not read the sponsor for a row that waits; it will name the one at the time of writing", "actor", e.actor, "error", sponsorErr)
	}
	if len(q.waiting) == 0 {
		p.retryRows(1)
	}
	q.waiting = append(q.waiting, e)
	slog.ErrorContext(ctx, "voice: audit write failed; a row about an agent waits for a later pass", "actor", e.actor, "action", e.action, "detail", e.detail, "error", err)
	if n < agentRowsKept {
		return
	}
	i := slices.IndexFunc(q.waiting, func(w voiceEvent) bool { return w.actor == e.actor && w.channelID == e.channelID })
	old := q.waiting[i]
	q.waiting = slices.Delete(q.waiting, i, i+1)
	slog.ErrorContext(ctx, "voice: too many rows about an agent wait to be written; the oldest will be missing from the audit log", "actor", old.actor, "action", old.action, "detail", old.detail, "at", old.at)
}

// retryRows notes that writing rows about agents has failed tried times in a
// row, and when a pass tries again; 0 is that none waits. The caller holds
// unwritten.order.
func (p *voicePoller) retryRows(tried int) {
	p.unwritten.tried = tried
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rowsAt = time.Time{}
	if tried != 0 {
		p.rowsAt = p.now().Add(auditBackoff(tried))
	}
}

// writeWaiting writes the rows that wait, if it is time to, until one cannot
// be written.
func (p *voicePoller) writeWaiting(ctx context.Context) {
	p.mu.Lock()
	due := !p.rowsAt.IsZero() && !p.now().Before(p.rowsAt)
	p.mu.Unlock()
	if !due {
		return
	}
	ctx = context.WithoutCancel(ctx)
	q := &p.unwritten
	q.order.Lock()
	defer q.order.Unlock()
	for len(q.waiting) != 0 {
		if err := p.writeEvent(ctx, q.waiting[0]); err != nil {
			p.retryRows(q.tried + 1)
			slog.WarnContext(ctx, "voice: rows about agents still cannot be written", "rows", len(q.waiting), "error", err)
			return
		}
		q.waiting = slices.Delete(q.waiting, 0, 1)
	}
	p.retryRows(0)
}
