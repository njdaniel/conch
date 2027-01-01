package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Closing a temporary room, and what is left of it (Permissions V2 B3g, issue
// #3236; docs/design/permissions-v2/03-design.md §6.2, §6.3). A room closes
// through closeTemporaryRoomTx and no other way, whichever trigger asked:
//
//   - nobody was in it for the grace period, or it was left over from before a
//     restart: CloseEmptyTemporaryRoom, asked by the voice poller;
//   - its owner, a manager of its lobby or a holder of manage_channels ended
//     it: EndTemporaryRoom;
//   - the feature was switched off: PutTemporaryRoomSettings.
//
// A closed room is an archived channel with no member. It is never opened
// again. Its messages are read by a moderator only (ReadClosedTemporaryRoom)
// and are purged after TemporaryRoomRetention (PurgeTemporaryRooms). The
// statements that touch the messages table are in audience.go.

// TemporaryRoomRetention is how long a closed room's messages are kept for its
// moderators (decision D-B3-5). It is compiled in and has no setting.
const TemporaryRoomRetention = 7 * 24 * time.Hour

// temporaryRoomLifecycleMigration is migration 95. It changes triggers and adds
// indexes, and sets an option of the search index: no row and no column.
//
// Message removals, revisions and guest attributions are permanent, and a
// message's payload never changes. That holds for every channel but one that
// is a closed temporary room, whose messages are deleted at the end of their
// retention; and there a payload may be taken away, never replaced
// (purgeRoomMessagesTx says when).
//
// channels_room_stays_closed holds the other half: no statement opens a closed
// room again or makes it an ordinary channel, so nothing can bring its
// messages back in front of anyone, or a room past the quotas. And
// channels_room_starts_empty keeps a channel that has messages from ever
// becoming a room, so that no mistake puts an ordinary channel's history in
// reach of the purge.
//
// secure-delete makes the search index overwrite a word when its message is
// edited or purged. Without it FTS5 only marks the word deleted, and it stays
// in the file until the index merges that part of itself, which may be never.
// The option is stored in the index and needs SQLite 3.42. Measured on 200,000
// messages: a post costs the same, an edit about 3 ms instead of 0.7.
//
// The indexes are for the purge: deleting a message asks each column that
// refers to one whether a row still does, and without them that question reads
// the whole table for every message deleted. They are partial and all but
// empty, so building one is a single read of its table.
var temporaryRoomLifecycleMigration = []string{
	`DROP TRIGGER IF EXISTS message_removals_no_delete`,
	`CREATE TRIGGER message_removals_no_delete BEFORE DELETE ON message_removals
WHEN NOT ` + closedRoomOfMessage("OLD.message_id") + `
BEGIN SELECT RAISE(ABORT, 'message removals are permanent'); END`,
	`DROP TRIGGER IF EXISTS message_revisions_no_delete`,
	`CREATE TRIGGER message_revisions_no_delete BEFORE DELETE ON message_revisions
WHEN NOT ` + closedRoomOfMessage("OLD.message_id") + `
BEGIN SELECT RAISE(ABORT, 'message revisions are append-only'); END`,
	`DROP TRIGGER IF EXISTS message_guest_attribution_no_delete`,
	`CREATE TRIGGER message_guest_attribution_no_delete BEFORE DELETE ON message_guest_attribution
WHEN NOT ` + closedRoomOfMessage("OLD.message_id") + `
BEGIN SELECT RAISE(ABORT, 'message guest attribution is immutable'); END`,
	`DROP TRIGGER IF EXISTS messages_only_body_changes`,
	`CREATE TRIGGER messages_only_body_changes BEFORE UPDATE ON messages
WHEN NEW.id IS NOT OLD.id OR NEW.channel_id IS NOT OLD.channel_id
  OR NEW.author_id IS NOT OLD.author_id OR NEW.created_at IS NOT OLD.created_at
  OR ((NEW.payload_schema IS NOT OLD.payload_schema OR NEW.payload_json IS NOT OLD.payload_json)
      AND NOT (NEW.payload_schema IS NULL AND NEW.payload_json IS NULL AND ` + closedRoomOfMessage("OLD.id") + `))
  OR NEW.audience_kind IS NOT OLD.audience_kind OR NEW.net_id IS NOT OLD.net_id
  OR NEW.thread_root_id IS NOT OLD.thread_root_id
BEGIN SELECT RAISE(ABORT, 'only a message body and edited_at may change'); END`,
	`CREATE TRIGGER channels_room_stays_closed BEFORE UPDATE OF archived_at, temporary ON channels
WHEN OLD.temporary = 1 AND OLD.archived_at IS NOT NULL
  AND (NEW.archived_at IS NULL OR NEW.temporary IS NOT 1)
BEGIN SELECT RAISE(ABORT, 'a closed temporary room stays closed'); END`,
	`CREATE TRIGGER channels_room_starts_empty BEFORE UPDATE OF temporary ON channels
WHEN ` + noRoomWithMessages + `
BEGIN SELECT RAISE(ABORT, 'a channel with messages cannot become a temporary room'); END`,
	`INSERT INTO messages_fts (messages_fts, rank) VALUES ('secure-delete', 1)`,
	`CREATE INDEX messages_by_bot_trigger ON messages (bot_in_reply_to) WHERE bot_in_reply_to IS NOT NULL`,
	`CREATE INDEX runs_by_message ON runs (message_id) WHERE message_id IS NOT NULL`,
	`CREATE INDEX runs_by_bot_trigger ON runs (bot_trigger_id) WHERE bot_trigger_id IS NOT NULL`,
}

// ErrTemporaryRoomsLive is the third kind of TemporaryRoomError: a lobby that
// cannot stop being one while a room started from it is live (HTTP 409
// temporary_rooms_live). Nothing was written.
var ErrTemporaryRoomsLive = errors.New("store: the lobby has live temporary rooms")

// ErrTemporaryRoomInUse is CloseEmptyTemporaryRoom's answer when somebody
// arrived in the meantime: the room stays open and nothing was written.
var ErrTemporaryRoomInUse = errors.New("store: the temporary room is in use")

// ClosedTemporaryRoom is a room that just closed, and what the server has to
// end after the commit: the live subscriptions of Members, who were in it, and
// VoiceRooms, its LiveKit rooms, which are retired in the store already.
type ClosedTemporaryRoom struct {
	ChannelID  int64
	Members    []int64
	VoiceRooms []VoiceRoom
}

// closeTemporaryRoomTx closes the room channelID for reason, and is the one
// way a room closes. In tx it
//
//   - removes every membership row, a banned person's included, as
//     RemoveChannelMember removes one, so each loses their manager grant and
//     their standing and is audited member_removed;
//   - lifts every voice mute in it (issue #3607);
//   - retires its live voice rooms and forgets their token holders. Unlike a
//     rotation it makes no next room: nobody may ask for a token again;
//   - archives the channel and clears its owner. The channel row, its audit
//     rows and, for a while, its messages stay;
//   - audits temporary_room_closed, once, with actor and reason.
//
// ok is false, and nothing is written, when channelID is no live temporary
// room: it is closed already, or is an ordinary channel, or none. So a room is
// closed once however many ask at once, since the write lock puts them in
// order.
//
// The server disconnects whoever is in LiveKit after the commit
// (Server.temporaryRoomClosed). When LiveKit does not answer, the close
// stands: the poller's sweep deletes any retired room LiveKit still lists,
// for as long as it lists it, and no token for that name is signed again.
func closeTemporaryRoomTx(ctx context.Context, tx execer, actor string, channelID int64, reason schema.TemporaryRoomCloseReason, now time.Time) (closed ClosedTemporaryRoom, ok bool, err error) {
	if !reason.Valid() {
		return ClosedTemporaryRoom{}, false, fmt.Errorf("store: close temporary room %d: unknown reason %q", channelID, reason)
	}
	room, err := channelByIDTx(ctx, tx, channelID)
	if errors.Is(err, ErrNotFound) {
		return ClosedTemporaryRoom{}, false, nil
	}
	if err != nil {
		return ClosedTemporaryRoom{}, false, err
	}
	if !room.Temporary || room.Archived() {
		return ClosedTemporaryRoom{}, false, nil
	}
	closed.ChannelID = channelID
	// The table and not liveMembers: no row may outlive the room, whoever's.
	if closed.Members, err = queryIDs(ctx, tx, "SELECT principal_id FROM channel_members WHERE channel_id = ? ORDER BY principal_id", channelID); err != nil {
		return ClosedTemporaryRoom{}, false, fmt.Errorf("store: close temporary room %d: list members: %w", channelID, err)
	}
	for _, id := range closed.Members {
		if _, err := removeChannelMemberTx(ctx, tx, actor, channelID, id, now); err != nil {
			return ClosedTemporaryRoom{}, false, err
		}
	}
	// Nobody comes back to a closed room, so nobody stays muted in it.
	if _, err := endVoiceMutesTx(ctx, tx, actor, channelID, 0, now); err != nil {
		return ClosedTemporaryRoom{}, false, err
	}
	if closed.VoiceRooms, err = retireVoiceRoomsTx(ctx, tx, channelID, now); err != nil {
		return ClosedTemporaryRoom{}, false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE channels SET archived_at = ?, room_owner_id = NULL WHERE id = ?", now.Unix(), channelID); err != nil {
		return ClosedTemporaryRoom{}, false, fmt.Errorf("store: close temporary room %d: %w", channelID, err)
	}
	if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionTemporaryRoomClosed, channelSubject(channelID),
		fmt.Sprintf("reason=%s lobby=%d members=%d", reason, room.LobbyID, len(closed.Members)), now); err != nil {
		return ClosedTemporaryRoom{}, false, err
	}
	return closed, true, nil
}

// closeLiveTemporaryRoomsTx closes every live room of the community, oldest
// first.
func closeLiveTemporaryRoomsTx(ctx context.Context, tx execer, actor string, reason schema.TemporaryRoomCloseReason, now time.Time) ([]ClosedTemporaryRoom, error) {
	ids, err := liveTemporaryRoomsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []ClosedTemporaryRoom
	for _, id := range ids {
		closed, ok, err := closeTemporaryRoomTx(ctx, tx, actor, id, reason, now)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, closed)
		}
	}
	return out, nil
}

// EndTemporaryRoom closes the room id for actorID (03 §6.3, "End early"),
// reason ended, in one IMMEDIATE transaction: the room's owner, a manager of
// the lobby it was started from, or a holder of manage_channels, as they stand
// under the write lock (roomVoiceStandingTx; ErrManagerRefused for anyone
// else). An actorID of 0 is a server run with --auth off. An id that is no
// temporary room is ErrNotFound. ok is false when the room was closed already:
// nothing was written, and it is no error, since the room is as they asked.
func (s *Store) EndTemporaryRoom(ctx context.Context, actor string, actorID, id int64, now time.Time) (closed ClosedTemporaryRoom, ok bool, err error) {
	now = now.Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		room, err := channelByIDTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if !room.Temporary {
			return fmt.Errorf("store: channel %d is no temporary room: %w", id, ErrNotFound)
		}
		// Before the standing: whoever ended it has none left, and asked
		// twice they are told the same twice.
		if room.Archived() {
			return nil
		}
		if _, err := roomVoiceStandingTx(ctx, tx, id, actorID); err != nil {
			return err
		}
		closed, ok, err = closeTemporaryRoomTx(ctx, tx, actor, id, schema.TemporaryRoomCloseEnded, now)
		return err
	})
	if err != nil {
		return ClosedTemporaryRoom{}, false, err
	}
	return closed, ok, nil
}

// CloseEmptyTemporaryRoom closes the room id, in which the server saw nobody,
// as the system. The store does not know who is connected, so two questions
// are asked again under the write lock, and either keeps the room
// (ErrTemporaryRoomInUse):
//
//   - a person became a member of it after emptySince, and is on their way in
//     (an agent keeps no room open). A zero emptySince asks nothing;
//   - still, the caller's memory of the room, says somebody arrived. It is
//     called inside the transaction and must not use the store.
//
// ok is false when the room was closed already.
func (s *Store) CloseEmptyTemporaryRoom(ctx context.Context, id int64, reason schema.TemporaryRoomCloseReason, emptySince, now time.Time, still func() bool) (closed ClosedTemporaryRoom, ok bool, err error) {
	now = now.Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		if !emptySince.IsZero() {
			var joined bool
			if err := tx.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM channel_members m JOIN principals p ON p.id = m.principal_id
				                WHERE m.channel_id = ? AND m.created_at > ? AND p.kind <> 'agent')`,
				id, emptySince.UnixMilli()).Scan(&joined); err != nil {
				return fmt.Errorf("store: close temporary room %d: look for a new member: %w", id, err)
			}
			if joined {
				return ErrTemporaryRoomInUse
			}
		}
		if !still() {
			return ErrTemporaryRoomInUse
		}
		var err error
		closed, ok, err = closeTemporaryRoomTx(ctx, tx, systemActor, id, reason, now)
		return err
	})
	if err != nil {
		return ClosedTemporaryRoom{}, false, err
	}
	return closed, ok, nil
}

// LiveTemporaryRooms is the ids of every live temporary room, oldest first.
func (s *Store) LiveTemporaryRooms(ctx context.Context) ([]int64, error) {
	return liveTemporaryRoomsTx(ctx, s.db)
}

func liveTemporaryRoomsTx(ctx context.Context, q execer) ([]int64, error) {
	ids, err := queryIDs(ctx, q, "SELECT id FROM channels WHERE temporary = 1 AND archived_at IS NULL ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("store: list live temporary rooms: %w", err)
	}
	return ids, nil
}

// HoldsTemporaryRoomOpen reports whether any of ids, the principals connected
// to a room's voice, keeps the room open. Everyone does but an agent (03
// §6.4): a room whose only participants are agents counts as empty. An id
// with no row is not known to be an agent, so it keeps the room.
func (s *Store) HoldsTemporaryRoomOpen(ctx context.Context, ids []int64) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return false, fmt.Errorf("store: encode a room's participants: %w", err)
	}
	var open bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM json_each(?) AS j
		                WHERE NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = j.value AND p.kind = 'agent'))`,
		string(raw)).Scan(&open); err != nil {
		return false, fmt.Errorf("store: read a room's participants: %w", err)
	}
	return open, nil
}

// refuseLobbyWithRoomsTx refuses (ErrTemporaryRoomsLive) a change that would
// end lobbyID's mark while a room started from it is live: such a room would
// have no lobby to take its bans and its managers from (03 §6.2).
func refuseLobbyWithRoomsTx(ctx context.Context, tx execer, lobbyID int64) error {
	var live int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM channels WHERE lobby_id = ? AND temporary = 1 AND archived_at IS NULL", lobbyID).Scan(&live); err != nil {
		return fmt.Errorf("store: count the live rooms of lobby %d: %w", lobbyID, err)
	}
	if live == 0 {
		return nil
	}
	return &TemporaryRoomError{Err: ErrTemporaryRoomsLive,
		Reason: fmt.Sprintf("temporary rooms started from this lobby are open (%d): end them first", live)}
}

// retireVoiceRoomsTx retires every live voice room of channelID and forgets
// who holds tokens for them, and returns them. No room takes their place
// (RotateVoiceRoom gives a channel one).
func retireVoiceRoomsTx(ctx context.Context, tx execer, channelID int64, now time.Time) ([]VoiceRoom, error) {
	rooms, err := queryVoiceRoomsTx(ctx, tx,
		`SELECT `+voiceRoomColumns+` FROM voice_rooms r WHERE r.channel_id = ? AND r.retired_at IS NULL ORDER BY r.id ASC`, channelID)
	if err != nil {
		return nil, fmt.Errorf("store: list the voice rooms of channel %d: %w", channelID, err)
	}
	for i := range rooms {
		rooms[i].RetiredAt = now
		if _, err := tx.ExecContext(ctx, "UPDATE voice_rooms SET retired_at = ? WHERE id = ?", now.UnixMilli(), rooms[i].ID); err != nil {
			return nil, fmt.Errorf("store: retire a voice room of channel %d: %w", channelID, err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM voice_room_holders WHERE room_id = ?", rooms[i].ID); err != nil {
			return nil, fmt.Errorf("store: forget the holders of a voice room of channel %d: %w", channelID, err)
		}
	}
	return rooms, nil
}

// ReadClosedTemporaryRoom reads up to limit messages of the closed room id for
// a moderator (decision D-B3-4 (a)): readerID must hold manage_channels or
// read_audit_log now (*PermissionError), and nobody else reads a closed room,
// its former owner and members included. The permission, the messages and the
// audit row temporary_room_read are one IMMEDIATE transaction, so nothing is
// read that is not recorded, and a permission lost since is seen.
//
// An id that is no temporary room is ErrNotFound. A room that is still open is
// ErrTemporaryRoomNotAllowed: it is read by being in it. page and limit are
// ListVisibleMessagesPage's, and more says that the page is not the last.
func (s *Store) ReadClosedTemporaryRoom(ctx context.Context, readerID, id int64, page MessagePage, limit int, now time.Time) (out []Message, more bool, err error) {
	now = now.Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		by := schema.PermManageChannels
		may, err := permittedTx(ctx, tx, readerID, by)
		if err != nil {
			return err
		}
		if !may {
			by = schema.PermReadAuditLog
			if err := requirePermissionTx(ctx, tx, readerID, by); err != nil {
				return err
			}
		}
		room, err := channelByIDTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if !room.Temporary {
			return fmt.Errorf("store: channel %d is no temporary room: %w", id, ErrNotFound)
		}
		if !room.Archived() {
			return &TemporaryRoomError{Err: ErrTemporaryRoomNotAllowed, Reason: "the temporary room is still open: only a closed one is read this way"}
		}
		if out, err = closedRoomMessagesTx(ctx, tx, id, page, limit+1); err != nil {
			return err
		}
		if more = len(out) > limit; more {
			out = out[:limit]
		}
		return appendAuditEventTx(ctx, tx, principalActor(readerID), schema.AuditActionTemporaryRoomRead, channelSubject(id),
			fmt.Sprintf("permission=%s messages=%d after=%d before=%d", by, len(out), page.After, page.Before), now)
	})
	if err != nil {
		return nil, false, err
	}
	return out, more, nil
}

// PurgeTemporaryRooms deletes the messages and the files of every room closed
// at or before now less TemporaryRoomRetention, and the text of the runs
// started in it, each room in its own IMMEDIATE transaction, audited
// temporary_room_purged by the system. The channel row and every audit row
// stay. One call takes at most roomPurgeBatch messages of a room, so that no
// other write waits long; more says to call again.
//
// A message under an open report is kept, with its files and what it answers,
// until the report is resolved and the next purge finds it free
// (reportedMessages). When the reports cannot be read the room keeps
// everything.
//
// It returns the hashes of the bytes the deleted files named, which the caller
// removes from the disk once UnreferencedBlobs says that nothing else names
// them (each has a note until then, BlobNotes), and how many rooms it purged
// something of. One room's failure stops no
// other: the failures are returned together, with what was done.
func (s *Store) PurgeTemporaryRooms(ctx context.Context, now time.Time) (hashes []string, purged int, more bool, err error) {
	now = now.Truncate(time.Millisecond)
	ids, err := purgeableRooms(ctx, s.db, now.Add(-TemporaryRoomRetention))
	if err != nil {
		return nil, 0, false, err
	}
	var failed error
	for _, id := range ids {
		var done roomPurge
		err := s.withImmediateTx(ctx, func(tx execer) error {
			var held []int64
			var err error
			if s.reportedMessages != nil {
				if held, err = s.reportedMessages(ctx, tx, id); err != nil {
					return fmt.Errorf("store: read the open reports on temporary room %d: %w", id, err)
				}
			}
			if done, err = purgeRoomMessagesTx(ctx, tx, id, held); err != nil {
				return err
			}
			if done.messages == 0 && done.files == 0 && done.runs == 0 {
				return nil
			}
			return appendAuditEventTx(ctx, tx, systemActor, schema.AuditActionTemporaryRoomPurged, channelSubject(id),
				fmt.Sprintf("messages=%d files=%d runs=%d kept=%d", done.messages, done.files, done.runs, done.kept), now)
		})
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		more = more || done.more
		if done.messages > 0 || done.files > 0 || done.runs > 0 {
			purged++
			hashes = append(hashes, done.hashes...)
		}
	}
	return hashes, purged, more, failed
}
