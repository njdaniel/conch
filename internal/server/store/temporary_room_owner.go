package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Who owns a temporary room after its creation (Permissions V2 B3h, issue
// #3237; docs/design/permissions-v2/03-design.md §6.5; ADR-014 A3, "Ownership
// lifecycle"). Ownership passes on in four ways, and passOnRoomTx or
// setRoomOwnerTx makes every one of them, in one IMMEDIATE transaction:
//
//   - the owner lost what an owner needs: settleRoomOwnersTx, which every
//     write that can take it away calls at the end of its own transaction
//     (TestRoomOwnerFactWriters lists them);
//   - the owner was out of the room for the grace period while others stayed:
//     PassOnTemporaryRoom, asked by the voice poller;
//   - the room has no owner and somebody in it may have it:
//     FillTemporaryRoomOwner, asked by the voice poller;
//   - a holder of manage_channels or a manager of the lobby says who:
//     ReassignTemporaryRoom.
//
// The store does not know who is connected. The server's voice poller does
// (OnRoomPresence), and that and LiveKit's JoinedAt are the only facts not
// read in the transaction. When LiveKit does not answer, nobody is known to be
// connected, so nobody is given a room; an absence is judged by the poller
// alone, from answers only.
//
// An owner's standing is the manager's in that one room. No function here
// writes can_decide: owning a room never lets anyone decide an approval.

// RoomParticipant is a person connected to a temporary room's voice, as the
// server's last look at LiveKit saw it. JoinedAt is LiveKit's own time for the
// connection, never conchd's; zero when LiveKit gave none.
type RoomParticipant struct {
	PrincipalID int64
	JoinedAt    time.Time
}

// RoomOwnerChange is one committed change of a temporary room's owner, for the
// server to tell the people concerned. From and To are 0 for nobody.
type RoomOwnerChange struct {
	ChannelID, From, To int64
	Reason              schema.TemporaryRoomOwnerChangeReason
}

// OnRoomPresence sets the function that says who is connected to a live
// temporary room now. The store calls it inside a write transaction, so it
// must answer from memory and must not use the store. Unset, or when it does
// not know, nobody is connected. There is one such function, as for
// OnRunsEnded.
func (s *Store) OnRoomPresence(fn func(roomID int64) []RoomParticipant) { s.roomPresence = fn }

// OnRoomOwnersChanged sets the function the store calls, after the commit and
// never inside a transaction, with the changes of owner that a call made
// besides what it was asked for. There is one such function, as for
// OnRunsEnded.
func (s *Store) OnRoomOwnersChanged(fn func([]RoomOwnerChange)) { s.roomOwnersChanged = fn }

// announceRoomOwners tells the OnRoomOwnersChanged function about moved, if
// there is anything in it.
func (s *Store) announceRoomOwners(moved []RoomOwnerChange) {
	if len(moved) > 0 && s.roomOwnersChanged != nil {
		s.roomOwnersChanged(moved)
	}
}

// roomOwners decides who may own a temporary room, in one transaction. The
// permission document and the quota are read once: nothing that decides about
// owners changes either.
type roomOwners struct {
	s    *Store
	doc  permissionDoc
	most int // temporary_rooms_owned_per_person
}

func (s *Store) roomOwnersTx(ctx context.Context, tx execer) (*roomOwners, error) {
	o := &roomOwners{s: s}
	var err error
	if o.doc, err = readPermissionDocTx(ctx, tx); err != nil {
		return nil, err
	}
	if o.most, err = s.temporaryRoomsOwnedPerPersonTx(ctx, tx); err != nil {
		// Nobody is under a quota that cannot be read. It must not stop the
		// disable, the ban or the brake that asks.
		slog.ErrorContext(ctx, "store: the quota of temporary rooms a person owns cannot be read; nobody is made an owner", "error", err)
		o.most = 0
	}
	return o, nil
}

// lostTx is why owner may not own room any more, as the transaction stands;
// "" when they may. It is every condition of ownership but the quota, which
// bounds one more room, and the connection, which has a grace period.
func (o *roomOwners) lostTx(ctx context.Context, tx execer, room Channel, owner int64) (schema.TemporaryRoomOwnerChangeReason, error) {
	barred, err := roomBarredTx(ctx, tx, room, owner)
	if err != nil {
		return "", err
	}
	if barred {
		return schema.TemporaryRoomOwnerBanned, nil
	}
	p, found, err := queryPrincipal(ctx, tx, owner)
	if err != nil {
		return "", err
	}
	// principalHolds is false for a guest and for a disabled or hidden
	// person. For an agent it reads the manifest, so agents are refused by
	// their kind. create_temporary_rooms needs use_voice; both are asked, so
	// that a change of that rule in the catalog changes nothing here.
	if !found || p.Kind != PrincipalHuman ||
		!principalHolds(p, o.doc, schema.PermCreateTemporaryRooms) || !principalHolds(p, o.doc, schema.PermUseVoice) {
		return schema.TemporaryRoomOwnerIneligible, nil
	}
	if in, err := isChannelMemberTx(ctx, tx, room.LobbyID, owner); err != nil || !in {
		return schema.TemporaryRoomOwnerIneligible, err
	}
	if in, err := isChannelMemberTx(ctx, tx, room.ID, owner); err != nil || !in {
		return schema.TemporaryRoomOwnerLeft, err
	}
	return "", nil
}

// mayOwnTx reports whether id, who is connected to room, may be given it now:
// they meet every condition of lostTx and are under the quota.
func (o *roomOwners) mayOwnTx(ctx context.Context, tx execer, room Channel, id int64) (bool, error) {
	if o.most <= 0 {
		return false, nil
	}
	if lost, err := o.lostTx(ctx, tx, room, id); err != nil || lost != "" {
		return false, err
	}
	owned, err := roomsOwnedTx(ctx, tx, id)
	return owned < o.most, err
}

// nextTx is who gets room: of the people connected to it, whoever LiveKit says
// joined first and mayOwnTx, or 0. A connection without a time comes after
// every one that has one, and equal times go by id. except is never chosen.
func (o *roomOwners) nextTx(ctx context.Context, tx execer, room Channel, except int64) (int64, error) {
	for _, c := range o.s.connected(room.ID) {
		if c.PrincipalID == except {
			continue
		}
		if ok, err := o.mayOwnTx(ctx, tx, room, c.PrincipalID); err != nil || ok {
			return c.PrincipalID, err
		}
	}
	return 0, nil
}

// connected is who is in the voice of roomID, in the order they are asked.
func (s *Store) connected(roomID int64) []RoomParticipant {
	if s.roomPresence == nil {
		return nil
	}
	in := slices.Clone(s.roomPresence(roomID))
	slices.SortFunc(in, func(a, b RoomParticipant) int {
		switch {
		case a.JoinedAt.IsZero() != b.JoinedAt.IsZero():
			if a.JoinedAt.IsZero() {
				return 1
			}
			return -1
		case !a.JoinedAt.Equal(b.JoinedAt):
			return a.JoinedAt.Compare(b.JoinedAt)
		}
		return cmp.Compare(a.PrincipalID, b.PrincipalID)
	})
	return in
}

// roomsOwnedTx is how many live temporary rooms id owns.
func roomsOwnedTx(ctx context.Context, tx execer, id int64) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, ownedRoomsCountSQL, id).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count the temporary rooms of %d: %w", id, err)
	}
	return n, nil
}

// passOnRoomTx gives room to the next person for reason, or, with nobody to
// have it, leaves it without an owner (reason none_eligible).
func (o *roomOwners) passOnRoomTx(ctx context.Context, tx execer, room Channel, reason schema.TemporaryRoomOwnerChangeReason, now time.Time) (RoomOwnerChange, error) {
	to, err := o.nextTx(ctx, tx, room, room.RoomOwnerID)
	if err != nil {
		return RoomOwnerChange{}, err
	}
	if to == 0 {
		reason = schema.TemporaryRoomOwnerNoneEligible
	}
	// The server's own rule gives the room, so the grant is an ordinary one;
	// it counts as such only for somebody who came into the room in an
	// ordinary way (ordinaryManagerTx).
	return setRoomOwnerTx(ctx, tx, systemActor, room, to, reason, true, now)
}

// setRoomOwnerTx makes to the owner of room, 0 for nobody: the former owner's
// manager grant is taken, the new one's written, and
// temporary_room_owner_changed is audited. It is the only writer of an owner
// after the creation, besides the close that clears it. The caller decided
// that to may own the room. The former owner may be out of the room already.
func setRoomOwnerTx(ctx context.Context, tx execer, actor string, room Channel, to int64, reason schema.TemporaryRoomOwnerChangeReason, ordinary bool, now time.Time) (RoomOwnerChange, error) {
	change := RoomOwnerChange{ChannelID: room.ID, From: room.RoomOwnerID, To: to, Reason: reason}
	if !reason.Valid() || change.From == to {
		return RoomOwnerChange{}, fmt.Errorf("store: change the owner of temporary room %d from %d to %d: reason %q", room.ID, change.From, to, reason)
	}
	var owner any
	if to != 0 {
		owner = to
	}
	// Compared again with the owner the caller read: a slip in the caller
	// must not write over another change.
	res, err := tx.ExecContext(ctx, "UPDATE channels SET room_owner_id = ? WHERE id = ? AND temporary = 1 AND archived_at IS NULL AND room_owner_id IS ?",
		owner, room.ID, nullableID(change.From))
	if err != nil {
		return RoomOwnerChange{}, fmt.Errorf("store: set the owner of temporary room %d: %w", room.ID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return RoomOwnerChange{}, fmt.Errorf("store: set the owner of temporary room %d: %d rows changed: %w", room.ID, n, err)
	}
	for _, g := range []struct {
		id      int64
		manages bool
	}{{change.From, false}, {to, true}} {
		if g.id == 0 {
			continue
		}
		p, err := principalByIDTx(ctx, tx, g.id)
		if err != nil {
			return RoomOwnerChange{}, err
		}
		// A former owner who was removed or banned has no membership left to
		// take the grant from.
		if _, err := setManagesTx(ctx, tx, actor, room.ID, p, g.manages, ordinary, now); err != nil && (g.manages || !errors.Is(err, ErrNotMember)) {
			return RoomOwnerChange{}, err
		}
	}
	return change, appendAuditEventTx(ctx, tx, actor, schema.AuditActionTemporaryRoomOwnerChanged, channelSubject(room.ID),
		fmt.Sprintf("from=%s to=%s reason=%s", roomOwnerName(change.From), roomOwnerName(to), reason), now)
}

// roomOwnerName is an owner in an audit detail.
func roomOwnerName(id int64) string {
	if id == 0 {
		return "none"
	}
	return principalActor(id)
}

// settleRoomOwnersTx passes on every live temporary room whose owner may not
// own it any more, at once and without a grace period (03 §6.5, "Downgrades").
// It runs in the transaction of the write that took something from them, after
// that write's last step, so that one commit takes both. owners are the people
// the write touched; none means everyone, for a change of a permission cell.
// The changes are added to moved, for the caller to announce after the commit.
//
// It costs one read when none of them owns a room. Otherwise it is bounded by
// the rooms they own and the people connected to those.
func (s *Store) settleRoomOwnersTx(ctx context.Context, tx execer, moved *[]RoomOwnerChange, now time.Time, owners ...int64) error {
	ids, err := ownedRoomIDsTx(ctx, tx, owners)
	if err != nil || len(ids) == 0 {
		return err
	}
	o, err := s.roomOwnersTx(ctx, tx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		room, err := channelByIDTx(ctx, tx, id)
		if err != nil {
			return err
		}
		reason, err := o.lostTx(ctx, tx, room, room.RoomOwnerID)
		if err != nil {
			return err
		}
		if reason == "" {
			continue
		}
		change, err := o.passOnRoomTx(ctx, tx, room, reason, now)
		if err != nil {
			return err
		}
		*moved = append(*moved, change)
	}
	return nil
}

// ownedRoomIDsTx is the live temporary rooms that owners own, oldest first;
// every owned one when owners is empty.
func ownedRoomIDsTx(ctx context.Context, tx execer, owners []int64) ([]int64, error) {
	const owned = "SELECT id FROM channels WHERE temporary = 1 AND archived_at IS NULL AND room_owner_id "
	query, args := owned+"IS NOT NULL ORDER BY id", []any(nil)
	if len(owners) > 0 {
		raw, err := json.Marshal(owners)
		if err != nil {
			return nil, fmt.Errorf("store: encode room owners: %w", err)
		}
		query, args = owned+"IN (SELECT value FROM json_each(?)) ORDER BY id", []any{string(raw)}
	}
	ids, err := queryIDs(ctx, tx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list owned temporary rooms: %w", err)
	}
	return ids, nil
}

// PassOnTemporaryRoom passes on the room id, whose owner from the server has
// not seen in it for the grace period (reason owner_left). ok is false, and
// nothing is written, when that is no longer so: the room is closed, it has
// another owner, or away, the caller's memory of the room asked under the
// write lock, says that the owner is back or on their way, or that nobody else
// is there any more. So a return that comes before the commit keeps the room,
// and one that comes after does not get it back. away must not use the store.
func (s *Store) PassOnTemporaryRoom(ctx context.Context, id, from int64, now time.Time, away func() bool) (change RoomOwnerChange, ok bool, err error) {
	return s.serverRoomOwnerTx(ctx, id, func(tx execer, room Channel, o *roomOwners) (RoomOwnerChange, bool, error) {
		if from == 0 || room.RoomOwnerID != from || !away() {
			return RoomOwnerChange{}, false, nil
		}
		change, err := o.passOnRoomTx(ctx, tx, room, schema.TemporaryRoomOwnerLeft, now.Truncate(time.Millisecond))
		return change, err == nil, err
	})
}

// FillTemporaryRoomOwner gives the ownerless room id to the first of the
// people connected to it who may own it (reason filled). ok is false, and
// nothing is written, when it has an owner, is closed, or nobody may.
//
// The person who owned the room last is passed over: ownership does not come
// back by itself (ADR-014 A3). They may be given it by ReassignTemporaryRoom,
// or as anyone may, after somebody else had it.
func (s *Store) FillTemporaryRoomOwner(ctx context.Context, id int64, now time.Time) (change RoomOwnerChange, ok bool, err error) {
	// Asked first without the write lock: most times there is nobody.
	if room, err := s.ChannelByID(ctx, id); err != nil {
		return RoomOwnerChange{}, false, err
	} else if to, _, err := s.fillerTx(ctx, s.db, room, nil); err != nil || to == 0 {
		return RoomOwnerChange{}, false, err
	}
	return s.serverRoomOwnerTx(ctx, id, func(tx execer, room Channel, o *roomOwners) (RoomOwnerChange, bool, error) {
		to, ok, err := s.fillerTx(ctx, tx, room, o)
		if err != nil || !ok {
			return RoomOwnerChange{}, false, err
		}
		change, err := setRoomOwnerTx(ctx, tx, systemActor, room, to, schema.TemporaryRoomOwnerFilled, true, now.Truncate(time.Millisecond))
		return change, err == nil, err
	})
}

// fillerTx is who the ownerless room goes to, if anyone. o is read when nil.
func (s *Store) fillerTx(ctx context.Context, tx execer, room Channel, o *roomOwners) (to int64, ok bool, err error) {
	if !room.Temporary || room.Archived() || room.RoomOwnerID != 0 {
		return 0, false, nil
	}
	if o == nil {
		if o, err = s.roomOwnersTx(ctx, tx); err != nil {
			return 0, false, err
		}
	}
	if len(s.connected(room.ID)) == 0 {
		return 0, false, nil
	}
	last, err := lastRoomOwnerTx(ctx, tx, room.ID)
	if err != nil {
		return 0, false, err
	}
	to, err = o.nextTx(ctx, tx, room, last)
	return to, err == nil && to != 0, err
}

// lastRoomOwnerTx is who owned the ownerless room id last, 0 for nobody. The
// audit row of the change that left it without an owner says so, and no column
// does. That row is always there and seldom old, and the trail is read from
// its end.
func lastRoomOwnerTx(ctx context.Context, tx execer, id int64) (int64, error) {
	var detail string
	switch err := tx.QueryRowContext(ctx, "SELECT detail FROM audit_events WHERE action = ? AND subject = ? ORDER BY id DESC LIMIT 1",
		schema.AuditActionTemporaryRoomOwnerChanged, channelSubject(id)).Scan(&detail); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("store: read the last owner of temporary room %d: %w", id, err)
	}
	var last int64
	if _, err := fmt.Sscanf(detail, "from=principal:%d ", &last); err != nil {
		return 0, fmt.Errorf("store: read the last owner of temporary room %d from the audit trail: %w", id, err)
	}
	return last, nil
}

// serverRoomOwnerTx runs change, one of the server's own changes of the owner
// of room id, in an IMMEDIATE transaction. A room that is closed or gone is
// left alone.
func (s *Store) serverRoomOwnerTx(ctx context.Context, id int64, change func(tx execer, room Channel, o *roomOwners) (RoomOwnerChange, bool, error)) (out RoomOwnerChange, ok bool, err error) {
	err = s.withImmediateTx(ctx, func(tx execer) error {
		out, ok = RoomOwnerChange{}, false
		room, err := channelByIDTx(ctx, tx, id)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil || !room.Temporary || room.Archived() {
			return err
		}
		o, err := s.roomOwnersTx(ctx, tx)
		if err != nil {
			return err
		}
		out, ok, err = change(tx, room, o)
		return err
	})
	if err != nil {
		return RoomOwnerChange{}, false, err
	}
	return out, ok, nil
}

// ReassignTemporaryRoom makes to the owner of the live room id for actorID (PUT
// /v1/temporary-rooms/{id}/owner; reason reassigned), in one IMMEDIATE
// transaction decided in this order:
//
//  1. id is a temporary room (ErrNotFound);
//  2. actorID holds manage_channels or manages the lobby now
//     (roomOversightTx, ErrManagerRefused). The room's owner as such may not
//     pass their own room on;
//  3. the room is open (ErrChannelArchived);
//  4. to is connected to it and may own it, by the checks of every other
//     change (ErrTemporaryRoomNotAllowed). One answer covers everyone who may
//     not, an unknown id included, and says nothing about why.
//
// changed is false when to owns it already: nothing was written. An actorID of
// 0 is a server run with --auth off.
func (s *Store) ReassignTemporaryRoom(ctx context.Context, actor string, actorID, id, to int64, now time.Time) (change RoomOwnerChange, changed bool, err error) {
	now = now.Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		change, changed = RoomOwnerChange{}, false
		room, err := channelByIDTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if !room.Temporary {
			return fmt.Errorf("store: channel %d is no temporary room: %w", id, ErrNotFound)
		}
		if err := roomOversightTx(ctx, tx, room, actorID); err != nil {
			return err
		}
		if room.Archived() {
			return ErrChannelArchived
		}
		if to != 0 && room.RoomOwnerID == to {
			return nil
		}
		o, err := s.roomOwnersTx(ctx, tx)
		if err != nil {
			return err
		}
		may := slices.ContainsFunc(s.connected(id), func(p RoomParticipant) bool { return p.PrincipalID == to })
		if may {
			if may, err = o.mayOwnTx(ctx, tx, room, to); err != nil {
				return err
			}
		}
		if !may {
			return roomRefusal(id, "this person cannot own the room now: it takes someone in its voice who may start a room and owns no more than the limit")
		}
		// The room's own rules did not choose this owner, so the grant is one
		// on standing, and is announced as any is (issue #3208), unless the
		// caller is the room's ordinary manager as well.
		ordinary, err := callerOrdinaryManagerTx(ctx, tx, id, actorID)
		if err != nil {
			return err
		}
		if change, err = setRoomOwnerTx(ctx, tx, actor, room, to, schema.TemporaryRoomOwnerReassigned, ordinary, now); err != nil {
			return err
		}
		changed = true
		return noticeManagesGrantByStandingTx(ctx, tx, actor, ordinary, id, to, actorID, now)
	})
	if err != nil {
		return RoomOwnerChange{}, false, err
	}
	return change, changed, nil
}

// roomOversightTx refuses, with ErrManagerRefused, everyone who neither holds
// manage_channels nor manages the lobby room was started from. Owning the room
// is not enough. An agent never passes: it holds manage_channels at the admin
// door only, which has no such action.
func roomOversightTx(ctx context.Context, tx execer, room Channel, actorID int64) error {
	if agent, err := principalIsAgentTx(ctx, tx, actorID); err != nil {
		return err
	} else if agent {
		return ErrManagerRefused
	}
	standing, err := memberActorStandingTx(ctx, tx, room.ID, actorID)
	if err == nil && standing != standingManager {
		return nil
	}
	if err != nil && !errors.Is(err, ErrManagerRefused) {
		return err
	}
	if room.LobbyID == 0 {
		return ErrManagerRefused
	}
	_, err = memberActorStandingTx(ctx, tx, room.LobbyID, actorID)
	return err
}

// roomManagerStandingTx is actorID's standing to manage channelID as its
// manager does: memberActorStandingTx's and, in a live temporary room without
// an owner, a manager's for a manager of its lobby (ADR-014 A3). byLobby says
// that it is the latter: they need not be in the room, and they get no way into
// an invite-only one, for themselves or for anyone (03 §6.7). So the adds do
// not ask this function, and UpdateTemporaryRoom does not let them open one.
func roomManagerStandingTx(ctx context.Context, tx execer, channelID, actorID int64) (standing memberActorStanding, byLobby bool, err error) {
	standing, err = memberActorStandingTx(ctx, tx, channelID, actorID)
	if !errors.Is(err, ErrManagerRefused) {
		return standing, false, err
	}
	room, roomErr := channelByIDTx(ctx, tx, channelID)
	if roomErr != nil {
		return 0, false, roomErr
	}
	if !room.Temporary || room.LobbyID == 0 || room.Archived() || room.RoomOwnerID != 0 {
		return 0, false, err
	}
	standing, err = memberActorStandingTx(ctx, tx, room.LobbyID, actorID)
	return standing, err == nil, err
}

// RoomOwners is the owner of each live temporary room of ids, 0 for one that
// has none. A room that is closed is not in it.
func (s *Store) RoomOwners(ctx context.Context, ids []int64) (map[int64]int64, error) {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("store: encode temporary rooms: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT c.id, COALESCE(c.room_owner_id, 0) FROM json_each(?) AS j JOIN channels c ON c.id = j.value
		 WHERE c.temporary = 1 AND c.archived_at IS NULL`, string(raw))
	if err != nil {
		return nil, fmt.Errorf("store: read the owners of temporary rooms: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]int64, len(ids))
	for rows.Next() {
		var id, owner int64
		if err := rows.Scan(&id, &owner); err != nil {
			return nil, fmt.Errorf("store: read the owners of temporary rooms: %w", err)
		}
		out[id] = owner
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the owners of temporary rooms: %w", err)
	}
	return out, nil
}
