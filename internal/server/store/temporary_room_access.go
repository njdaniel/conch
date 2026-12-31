package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Access to a temporary voice room (Permissions V2 B3f, issue #3235;
// docs/design/permissions-v2/03-design.md §6.4, "Access", and §6.9): joining
// it, being added to it, switching it between member-visible and invite-only,
// what a ban on its lobby does to it, and the writes that refuse a room.
//
// Every function here that takes a tx reads what it decides on inside the
// caller's IMMEDIATE transaction, so a join, an add, a ban and a switch that
// meet are decided one after the other, each on what the one before it left.

// ErrRoomFull is a join of, or an add to, a temporary room that has as many
// members as its capacity (HTTP 409 room_full). Nothing was written.
var ErrRoomFull = errors.New("store: the temporary room is full")

// roomNotDefault refuses a temporary room as a default channel.
const roomNotDefault = "a temporary room cannot be a default channel"

// roomNotLanding refuses a temporary room as an invite's channel, at the
// invite's creation and at its redemption.
const roomNotLanding = "a link cannot land anyone in a temporary room"

// RoomBansNotAtDoor refuses the admin door a room's bans: here, and where the
// door is asked to raise an approval for it.
const RoomBansNotAtDoor = "a temporary room's bans cannot be read or lifted through the admin door"

// roomRefusal is an act that temporary room roomID does not allow, for the
// caller to answer and audit.
func roomRefusal(roomID int64, reason string) *TemporaryRoomError {
	return &TemporaryRoomError{Err: ErrTemporaryRoomNotAllowed, Reason: reason, RoomID: roomID}
}

// refuseRoomTx refuses a write on channelID, with reason, when it is a
// temporary room, live or closed. It is the store's half of 03 §6.9, for the
// writes whose channel the route table cannot see (it is in the body, or in a
// stored request) and for those that found it by name: a room can take the
// name between the table's look-up and the handler's.
func refuseRoomTx(ctx context.Context, tx execer, channelID int64, reason string) error {
	room, err := isTemporaryRoomTx(ctx, tx, channelID)
	if err != nil || !room {
		return err
	}
	return roomRefusal(channelID, reason)
}

// refuseRoomGrantsTx refuses a manifest that grants an agent anything in a
// temporary room: what an agent may do in a room comes from its grants on the
// lobby, never from one on the room (03 §6.9).
func refuseRoomGrantsTx(ctx context.Context, tx execer, grants []schema.ChannelGrant) error {
	for _, g := range grants {
		if err := refuseRoomTx(ctx, tx, g.ChannelID, "a manifest cannot grant a temporary room: an agent's rights there come from the lobby"); err != nil {
			return err
		}
	}
	return nil
}

// refuseAgentRoomAddTx refuses an add to a temporary room by an agent: the
// AI-admin door's add_channel_member (03 §6.9). actorID is who acts, 0 for
// nobody.
func refuseAgentRoomAddTx(ctx context.Context, tx execer, channelID, actorID int64) error {
	agent, err := principalIsAgentTx(ctx, tx, actorID)
	if err != nil || !agent {
		return err
	}
	return refuseRoomTx(ctx, tx, channelID, "an AI administrator cannot add anyone to a temporary room")
}

// refuseDoorRoomBansTx refuses the admin door a temporary room's ban list and
// the lifting of a room's ban, for an agent and for an operator at the door
// alike (issue #3235). A room's bans are its owner's and, over REST, those of
// the holders of manage_channels; the design gives the door neither. ctx says
// whether the door dispatched the request (WithAdminDispatch).
func refuseDoorRoomBansTx(ctx context.Context, tx execer, channelID int64) error {
	if !adminDispatched(ctx) {
		return nil
	}
	return refuseRoomTx(ctx, tx, channelID, RoomBansNotAtDoor)
}

// roomBarredTx reports whether principalID is banned from room or from the
// lobby it was started from. A ban on the lobby bars its rooms too; a ban on a
// room bars nothing else (03 §6.4, "Ban checks").
func roomBarredTx(ctx context.Context, tx execer, room Channel, principalID int64) (bool, error) {
	for _, id := range []int64{room.LobbyID, room.ID} {
		if banned, err := channelBannedTx(ctx, tx, id, principalID); err != nil || banned {
			return banned, err
		}
	}
	return false, nil
}

// roomHasPlaceTx is ErrRoomFull when room has as many members as its capacity.
// Agents count. A disabled member does not: they keep their row, but cannot be
// in the room. Neither a capacity set below the number of members nor a member
// who is enabled again takes anybody out; the room only lets nobody in.
func roomHasPlaceTx(ctx context.Context, tx execer, room Channel) error {
	var members int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+liveMembers+" m JOIN principals p ON p.id = m.principal_id WHERE m.channel_id = ? AND p.disabled_at IS NULL", room.ID).Scan(&members); err != nil {
		return fmt.Errorf("store: count members of temporary room %d: %w", room.ID, err)
	}
	if members >= room.Capacity {
		return ErrRoomFull
	}
	return nil
}

// mayJoinLobbyTx reports whether principalID, a member of the community not
// banned from lobbyID, is in it or could join it themselves: it is public and
// not archived.
func mayJoinLobbyTx(ctx context.Context, tx execer, lobbyID, principalID int64) (bool, error) {
	if in, err := isChannelMemberTx(ctx, tx, lobbyID, principalID); err != nil || in {
		return in, err
	}
	lobby, err := channelByIDTx(ctx, tx, lobbyID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil && lobby.Visibility == schema.ChannelPublic && !lobby.Archived(), err
}

// JoinTemporaryRoom joins principalID to temporary room roomID themselves (POST
// /v1/temporary-rooms/{id}/join; 03 §6.3 and §6.4). It is a self-join of a
// public channel with the room's own checks, all in one IMMEDIATE transaction,
// decided in this order:
//
//  1. the caller is a member of the community (ErrChannelNotJoinable: a guest
//     never joins this way, and an agent by JoinTemporaryRoomAsAgent);
//  2. roomID is a live temporary room (ErrNotFound);
//  3. a member of it gets their membership back unchanged;
//  4. it is member-visible (ErrNotFound: an invite-only room is joined only by
//     being added, and says no more than a closed one or none);
//  5. the caller is banned from neither the room nor its lobby, and may join
//     the lobby (ErrChannelNotJoinable);
//  6. the caller holds use_voice now (*PermissionError);
//  7. the room has a place (ErrRoomFull).
//
// The membership is written as any self-join is (selfJoinTx), with its
// provenance, its notice and confirmStanding. A switch to invite-only that
// commits first is what step 4 reads, so a join in flight is refused.
func (s *Store) JoinTemporaryRoom(ctx context.Context, roomID, principalID int64, confirmStanding bool, now time.Time) (SelfJoin, error) {
	var res SelfJoin
	err := s.withImmediateTx(ctx, func(tx execer) error {
		member, err := isMemberTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if !member {
			return ErrChannelNotJoinable
		}
		res, err = joinRoomTx(ctx, tx, roomID, principalID, confirmStanding, now, func(room Channel) error {
			barred, err := roomBarredTx(ctx, tx, room, principalID)
			if err != nil {
				return err
			}
			if !barred {
				may, err := mayJoinLobbyTx(ctx, tx, room.LobbyID, principalID)
				if err != nil {
					return err
				}
				barred = !may
			}
			if barred {
				return ErrChannelNotJoinable
			}
			return requirePermissionTx(ctx, tx, principalID, schema.PermUseVoice)
		})
		return err
	})
	if err != nil {
		return SelfJoin{}, err
	}
	return res, nil
}

// JoinTemporaryRoomAsAgent is JoinTemporaryRoom for agent agentID, whose
// request came with credential credID. An agent joins by the lobby's grants
// (03 §6.4, "Agents in temporary rooms"): where a person is asked whether they
// may join the lobby, it is asked whether it would have voice in the room by
// the rule the voice routes and the passes go by (agentRoomRulingTx): in the
// lobby, with voice.join and a voice grant on the lobby, and with everyone who
// stands behind the credential covered there.
//
// Without that the answer is ErrNotFound, as for a room that is not there: an
// agent outside a room may not know of it. With it the agent is told what a
// person is: banned from the room (ErrChannelNotJoinable), no use_voice or its
// own switch off (*PermissionError), or full (ErrRoomFull; agents count). The
// caller has asked whether the credential is live.
func (s *Store) JoinTemporaryRoomAsAgent(ctx context.Context, roomID, agentID, credID int64, confirmStanding bool, now time.Time) (SelfJoin, error) {
	var res SelfJoin
	err := s.withImmediateTx(ctx, func(tx execer) (err error) {
		res, err = joinRoomTx(ctx, tx, roomID, agentID, confirmStanding, now, func(room Channel) error {
			enter, err := agentRoomEntryTx(ctx, tx, agentID, credID)
			if err != nil {
				return err
			}
			return enter(room)
		})
		return err
	})
	if err != nil {
		return SelfJoin{}, err
	}
	return res, nil
}

// agentRoomEntryTx is whether agent agentID, with credential credID, may enter
// a live, member-visible temporary room that it is not in, for each room asked:
// nil, or why not in the errors of JoinTemporaryRoomAsAgent. Whether there is a
// place is not asked. The channel directory lists by it what an agent could
// join (ChannelDirectoryForAgent). The answer is good inside tx only.
func agentRoomEntryTx(ctx context.Context, tx execer, agentID, credID int64) (func(room Channel) error, error) {
	ruling, err := agentRoomRulingTx(ctx, tx, agentID, credID)
	if err != nil {
		return nil, err
	}
	return func(room Channel) error {
		v, err := ruling(room)
		if err != nil {
			return err
		}
		if !v.Any() {
			return fmt.Errorf("store: agent %d has no voice in the lobby of temporary room %d: %w", agentID, room.ID, ErrNotFound)
		}
		barred, err := roomBarredTx(ctx, tx, room, agentID)
		if err != nil {
			return err
		}
		if barred {
			return ErrChannelNotJoinable
		}
		if !v.Held {
			return &PermissionError{Err: ErrPermissionDenied, Permission: schema.PermUseVoice,
				Reason: "this agent may not use voice"}
		}
		return nil
	}, nil
}

// joinRoomTx is steps 2 to 4 and 7 of a join of temporary room roomID, and the
// join itself. admit is what stands between: whether principalID may join
// room, which is live, member-visible and one they are not in.
func joinRoomTx(ctx context.Context, tx execer, roomID, principalID int64, confirmStanding bool, now time.Time, admit func(room Channel) error) (SelfJoin, error) {
	room, err := channelByIDTx(ctx, tx, roomID)
	if err != nil {
		return SelfJoin{}, err
	}
	if !room.Temporary || room.Archived() {
		return SelfJoin{}, fmt.Errorf("store: channel %d is no live temporary room: %w", roomID, ErrNotFound)
	}
	in, err := isChannelMemberTx(ctx, tx, roomID, principalID)
	if err != nil {
		return SelfJoin{}, err
	}
	if in {
		m, err := channelMemberTx(ctx, tx, roomID, principalID)
		if err != nil {
			return SelfJoin{}, err
		}
		room.Manages = m.Manages
		return SelfJoin{Channel: room, Member: m}, nil
	}
	if room.Visibility != schema.ChannelPublic {
		return SelfJoin{}, fmt.Errorf("store: temporary room %d is invite-only: %w", roomID, ErrNotFound)
	}
	if err := admit(room); err != nil {
		return SelfJoin{}, err
	}
	if err := roomHasPlaceTx(ctx, tx, room); err != nil {
		return SelfJoin{}, err
	}
	return selfJoinTx(ctx, tx, room, principalID, confirmStanding, now.Truncate(time.Millisecond))
}

// admitToRoomTx is the room's own checks of an add (03 §6.4), for an actor
// whose standing is decided and a target who exists and whom that standing may
// add. It passes every channel that is no temporary room, and whoever is already
// in the room. In a room it refuses, whoever asks:
//
//   - someone banned from the lobby or the room (ErrNotAddable);
//   - a guest, and an agent while the room is member-visible, which an agent
//     enters by the lobby's grants (JoinTemporaryRoomAsAgent)
//     (ErrTemporaryRoomNotAllowed).
//     An invite-only room takes an agent as a private channel does; that the
//     room's owner adds none is checkManagerAddTargetTx's;
//   - a person who does not hold use_voice now. The room's owner is told no
//     more than ErrNotAddable, since it is not theirs to know who was stopped
//     from using voice;
//   - anyone, when the room is full (ErrRoomFull).
func admitToRoomTx(ctx context.Context, tx execer, standing memberActorStanding, channelID, targetID int64) error {
	room, err := channelByIDTx(ctx, tx, channelID)
	if err != nil || !room.Temporary {
		return err
	}
	switch barred, err := roomBarredTx(ctx, tx, room, targetID); {
	case err != nil:
		return err
	case barred:
		return ErrNotAddable
	}
	if in, err := isChannelMemberTx(ctx, tx, channelID, targetID); err != nil || in {
		return err
	}
	target, err := principalByIDTx(ctx, tx, targetID)
	if err != nil {
		return err
	}
	switch {
	case target.guestTarget():
		return roomRefusal(channelID, "a guest cannot be in a temporary room")
	case target.Kind == PrincipalAgent:
		if room.Visibility == schema.ChannelPublic {
			return roomRefusal(channelID, "an agent can be added to an invite-only temporary room only")
		}
	default:
		voice, err := permittedTx(ctx, tx, targetID, schema.PermUseVoice)
		if err != nil {
			return err
		}
		if !voice && standing == standingManager {
			return ErrNotAddable
		}
		if !voice {
			return roomRefusal(channelID, "this person may not use voice")
		}
	}
	return roomHasPlaceTx(ctx, tx, room)
}

// addSelfJoinedAgentTx makes the membership of an agent that joined invite-only
// temporary room roomID itself, while the room was member-visible, one that
// addedBy gave it (0 for no principal), and reports whether there was such a
// row (issue #3662). It has voice there by the lobby's grants from then on
// (agentVoiceInTx), and only a holder of manage_channels may take it out. When
// it joined stays as it was. It changes no row in a member-visible room, nor a
// person's, nor an agent's that somebody added.
//
// It is for the add of a holder of manage_channels alone (putChannelMember,
// past its branch for managers): a room's owner adds no agent, one already in
// the room included (checkManagerAddTargetTx).
func addSelfJoinedAgentTx(ctx context.Context, tx execer, roomID, principalID, addedBy int64, via schema.ChannelMembershipVia) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE channel_members SET added_by = ?, via = ?
		 WHERE channel_id = ? AND principal_id = ? AND added_by = principal_id
		   AND EXISTS (SELECT 1 FROM channels WHERE id = ? AND temporary = 1 AND visibility != ?)
		   AND EXISTS (SELECT 1 FROM principals WHERE id = ? AND kind = ?)`,
		nullableID(addedBy), string(via), roomID, principalID, roomID, string(schema.ChannelPublic), principalID, string(PrincipalAgent))
	if err != nil {
		return false, fmt.Errorf("store: add agent %d, already in temporary room %d: %w", principalID, roomID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: add agent %d, already in temporary room %d: %w", principalID, roomID, err)
	}
	return n > 0, nil
}

// switchRoomAccessTx makes room member-visible or invite-only, for actor
// (callerID, whose standing the caller decided), and returns who it took out
// (03 §6.4, "Visibility transitions"). It writes nothing when the room already
// is as asked.
//
// Everyone in the room stays in it, except that a room becoming
// member-visible re-checks the bans of the room and of its lobby for each of
// them: a banned member's row is removed as a ban removes it, and the caller
// ends their sockets and media. Whether the new visibility is the room's own
// is decided as for any channel (issue #3147): it is when an ordinary manager
// set it, which the room's owner is. Audited temporary_room_access_changed.
//
// While the room has an owner, a manager of its lobby may not switch it, nor
// add anyone to it (ADR-014 A3): that would let them in. They manage a room
// without an owner, but still get no way into it: UpdateTemporaryRoom lets them
// make it invite-only and not the reverse, and the adds do not know them at all
// (roomManagerStandingTx, issue #3237).
func (s *Store) switchRoomAccessTx(ctx context.Context, tx execer, moved *[]RoomOwnerChange, actor string, callerID int64, room Channel, to schema.TemporaryRoomAccess, now time.Time) (removed []int64, changed bool, err error) {
	from := roomAccess(room)
	if to == from {
		return nil, false, nil
	}
	visibility := schema.ChannelPrivate
	if to == schema.TemporaryRoomMemberVisible {
		visibility = schema.ChannelPublic
	}
	ordinary, err := callerOrdinaryManagerTx(ctx, tx, room.ID, callerID)
	if err != nil {
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE channels SET visibility = ?, visibility_ordinary = ? WHERE id = ?",
		string(visibility), boolInt(ordinary), room.ID); err != nil {
		return nil, false, fmt.Errorf("store: set access of temporary room %d: %w", room.ID, err)
	}
	if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionTemporaryRoomAccessChanged, channelSubject(room.ID),
		fmt.Sprintf("from=%s to=%s actor=%s", from, to, actor), now); err != nil {
		return nil, false, err
	}
	if to != schema.TemporaryRoomMemberVisible {
		return nil, true, nil
	}
	// The raw rows: a row that outlived a ban counts for nothing (liveMembers),
	// and it goes here.
	banned, err := roomIDsTx(ctx, tx,
		`SELECT m.principal_id FROM channel_members m WHERE m.channel_id = ?
		   AND EXISTS (SELECT 1 FROM channel_bans b WHERE b.principal_id = m.principal_id AND b.channel_id IN (m.channel_id, ?))
		 ORDER BY m.principal_id`, room.ID, room.LobbyID)
	if err != nil {
		return nil, false, fmt.Errorf("store: re-check bans of temporary room %d: %w", room.ID, err)
	}
	for _, id := range banned {
		if err := s.banFromRoomTx(ctx, tx, moved, actor, room.ID, room.RoomOwnerID, id, now); err != nil {
			return nil, false, err
		}
	}
	return banned, true, nil
}

// roomAccess is room's access, as its visibility stores it.
func roomAccess(room Channel) schema.TemporaryRoomAccess {
	if room.Visibility == schema.ChannelPublic {
		return schema.TemporaryRoomMemberVisible
	}
	return schema.TemporaryRoomInviteOnly
}

// lobbyBanRoomsTx is what a ban of principalID from channelID does to
// temporary rooms, in the ban's transaction (03 §6.4, "Ban checks"): they are
// removed from every room started from channelID, and the rooms are returned
// so that the caller ends their sockets and media there. A ban from a room
// itself reaches no other channel.
func (s *Store) lobbyBanRoomsTx(ctx context.Context, tx execer, moved *[]RoomOwnerChange, actor string, channelID, principalID int64, now time.Time) ([]int64, error) {
	ch, err := channelByIDTx(ctx, tx, channelID)
	if err != nil {
		return nil, err
	}
	if ch.Temporary {
		// BanChannelMember removed them; here only the ownership is left.
		return nil, s.roomOwnerBannedTx(ctx, tx, moved, ch.RoomOwnerID, principalID, now)
	}
	rooms, err := roomIDsTx(ctx, tx,
		`SELECT c.id FROM channels c JOIN channel_members m ON m.channel_id = c.id
		 WHERE c.temporary = 1 AND c.lobby_id = ? AND m.principal_id = ? ORDER BY c.id`, channelID, principalID)
	if err != nil {
		return nil, fmt.Errorf("store: rooms of lobby %d with %d in them: %w", channelID, principalID, err)
	}
	for _, id := range rooms {
		room, err := channelByIDTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if err := s.banFromRoomTx(ctx, tx, moved, actor, id, room.RoomOwnerID, principalID, now); err != nil {
			return nil, err
		}
	}
	return rooms, nil
}

// roomIDsTx reads the ids query selects, all of them before the caller writes.
func roomIDsTx(ctx context.Context, tx execer, query string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scanIDs(rows)
}

// banFromRoomTx removes principalID, whom a ban bars, from room roomID.
func (s *Store) banFromRoomTx(ctx context.Context, tx execer, moved *[]RoomOwnerChange, actor string, roomID, ownerID, principalID int64, now time.Time) error {
	if _, err := cleanMembershipTx(ctx, tx, actor, roomID, principalID, now); err != nil {
		return err
	}
	return s.roomOwnerBannedTx(ctx, tx, moved, ownerID, principalID, now)
}

// roomOwnerBannedTx is the transfer a ban causes (03 §6.4 and §6.5; issue
// #3237): when principalID, just banned from a room or its lobby and out of it,
// is ownerID, the room's owner, ownership passes on in this transaction, with
// reason owner_banned. The change is added to moved. A ban on the lobby bars
// them from every room of theirs that it started, so the first call may pass on
// more than one; the later ones then find another owner.
func (s *Store) roomOwnerBannedTx(ctx context.Context, tx execer, moved *[]RoomOwnerChange, ownerID, principalID int64, now time.Time) error {
	if ownerID != principalID {
		return nil
	}
	return s.settleRoomOwnersTx(ctx, tx, moved, now, principalID)
}
