package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Voice mutes (issue #3607, docs/design/moderation.md §12): a moderator mutes
// a person's microphone for everyone in one channel. A mute is a durable
// (channel, principal) row, as a ban is. It is not tied to a membership, a
// credential or a connection: leaving the channel and coming back, or joining
// voice again, finds it in force. It says nothing about a camera or a screen
// share, and nothing about any other channel.
//
// The row is the decision. What LiveKit lets the person publish follows from
// it: the server reads it at every permission it writes and every token it
// signs (VoiceMuted), and every pass over a room compares the two
// (VoiceMutedIn).
//
// A row goes when the mute is lifted, when a temporary room closes
// (closeTemporaryRoomTx) and when the person's account is hidden
// (HidePrincipal), so none is left to mean something later; each of these is
// audited. A guest's stays when their visit ends, and is never read again: that
// account can join nothing any more. Archiving an ordinary channel keeps its
// mutes, since it can be restored.

// ErrOwnVoiceMute refuses somebody who would lift their own mute without being
// an owner or holding manage_channels. It is an ErrManagerRefused, and is said
// whether or not they are muted.
var ErrOwnVoiceMute = fmt.Errorf("you cannot lift your own mute: %w", ErrManagerRefused)

// VoiceMute is one row of a channel's list of mutes. CreatedBy is 0 for a mute
// made with authentication off. Name is the principal's current name.
type VoiceMute struct {
	PrincipalID int64
	Name        string
	CreatedBy   int64
	CreatedAt   time.Time
}

// MuteInVoice mutes principalID's microphone in channelID for everyone, and
// reports whether that changed anything: a repeat keeps the first mute, with
// who made it and when, and writes nothing. The checks, the row and the audit
// row voice_server_muted are one IMMEDIATE transaction.
//
//   - Who may: whoever may remove a person from voice (roomVoiceStandingTx),
//     ErrManagerRefused for anyone else, and never an agent. An actorID of 0
//     is a server run with --auth off.
//   - Whom: a member of the channel, in voice or not, else
//     ErrPrincipalNotFound. Managers may mute each other and an owner; only in
//     a temporary room is somebody with no more than a manager's standing
//     refused an owner or a holder of manage_channels (roomProtectedTargetTx).
func (s *Store) MuteInVoice(ctx context.Context, actor string, channelID, principalID, actorID int64) (changed bool, err error) {
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		changed = false
		standing, err := voiceMuteStandingTx(ctx, tx, channelID, principalID, actorID)
		if err != nil {
			return err
		}
		if standing == standingManager {
			if err := roomProtectedTargetTx(ctx, tx, channelID, principalID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO channel_voice_mutes (channel_id, principal_id, created_by, created_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT (channel_id, principal_id) DO NOTHING`,
			channelID, principalID, nullableID(actorID), now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: mute %d in the voice of channel %d: %w", principalID, channelID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: mute %d in the voice of channel %d: %w", principalID, channelID, err)
		}
		if n == 0 {
			return nil
		}
		changed = true
		return appendAuditEventTx(ctx, tx, actor, schema.AuditActionVoiceServerMuted, channelSubject(channelID), memberDetail(principalID), now)
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// UnmuteInVoice lifts principalID's mute in channelID, whoever made it, and
// reports whether there was one; without one it writes nothing. Who may and
// whom is as for MuteInVoice, with two differences: nobody lifts their own but
// an owner or a holder of manage_channels (ErrOwnVoiceMute), and a temporary
// room protects nobody from being unmuted.
func (s *Store) UnmuteInVoice(ctx context.Context, actor string, channelID, principalID, actorID int64) (changed bool, err error) {
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		changed = false
		standing, err := voiceMuteStandingTx(ctx, tx, channelID, principalID, actorID)
		if err != nil {
			return err
		}
		if standing == standingManager && actorID == principalID {
			return ErrOwnVoiceMute
		}
		n, err := endVoiceMutesTx(ctx, tx, actor, channelID, principalID, now)
		changed = n > 0
		return err
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// voiceMuteStandingTx is actorID's standing to mute and unmute in channelID,
// once principalID is known to be a member of it. The standing is judged
// first, so that nobody without it learns anything about the target.
func voiceMuteStandingTx(ctx context.Context, tx execer, channelID, principalID, actorID int64) (memberActorStanding, error) {
	if err := checkChannelExistsTx(ctx, tx, channelID); err != nil {
		return 0, err
	}
	standing, err := voiceMuteActorTx(ctx, tx, channelID, actorID)
	if err != nil {
		return 0, err
	}
	member, err := isChannelMemberTx(ctx, tx, channelID, principalID)
	if err != nil {
		return 0, err
	}
	if !member {
		return 0, ErrPrincipalNotFound
	}
	return standing, nil
}

// voiceMuteActorTx is roomVoiceStandingTx for people only. An AI administrator
// holding manage_channels has an operator's standing elsewhere; muting is not
// one of its actions (design §12.2).
func voiceMuteActorTx(ctx context.Context, tx execer, channelID, actorID int64) (memberActorStanding, error) {
	if actorID != 0 {
		p, found, err := queryPrincipal(ctx, tx, actorID)
		if err != nil {
			return 0, err
		}
		if !found || p.Kind != PrincipalHuman {
			return 0, ErrManagerRefused
		}
	}
	return roomVoiceStandingTx(ctx, tx, channelID, actorID)
}

// endVoiceMutesTx deletes the mutes of principalID in channelID, where 0 is
// every principal or every channel, with one voice_server_unmuted row each,
// and returns how many there were.
func endVoiceMutesTx(ctx context.Context, tx execer, actor string, channelID, principalID int64, now time.Time) (int, error) {
	const where = `WHERE (? = 0 OR channel_id = ?) AND (? = 0 OR principal_id = ?)`
	args := []any{channelID, channelID, principalID, principalID}
	type mute struct{ channel, principal int64 }
	var mutes []mute
	rows, err := tx.QueryContext(ctx, `SELECT channel_id, principal_id FROM channel_voice_mutes `+where+` ORDER BY channel_id, principal_id`, args...)
	if err != nil {
		return 0, fmt.Errorf("store: read the voice mutes to end: %w", err)
	}
	for rows.Next() {
		var m mute
		if err := rows.Scan(&m.channel, &m.principal); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("store: read the voice mutes to end: %w", err)
		}
		mutes = append(mutes, m)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return 0, fmt.Errorf("store: read the voice mutes to end: %w", err)
	}
	if len(mutes) == 0 {
		return 0, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM channel_voice_mutes `+where, args...); err != nil {
		return 0, fmt.Errorf("store: end voice mutes: %w", err)
	}
	for _, m := range mutes {
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionVoiceServerUnmuted, channelSubject(m.channel), memberDetail(m.principal), now); err != nil {
			return 0, err
		}
	}
	return len(mutes), nil
}

// VoiceMuted reports whether principalID is muted in channelID's voice now.
func (s *Store) VoiceMuted(ctx context.Context, channelID, principalID int64) (bool, error) {
	var one int
	switch err := s.db.QueryRowContext(ctx,
		"SELECT 1 FROM channel_voice_mutes WHERE channel_id = ? AND principal_id = ?", channelID, principalID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: check the voice mute of %d in channel %d: %w", principalID, channelID, err)
	}
	return true, nil
}

// VoiceMutedIn is everybody muted in channelID's voice now, in the channel or
// not, in order of id.
func (s *Store) VoiceMutedIn(ctx context.Context, channelID int64) ([]int64, error) {
	ids, err := queryIDs(ctx, s.db, "SELECT principal_id FROM channel_voice_mutes WHERE channel_id = ? ORDER BY principal_id", channelID)
	if err != nil {
		return nil, fmt.Errorf("store: list who is muted in channel %d: %w", channelID, err)
	}
	return ids, nil
}

// ListVoiceMutes is a page of the mutes of channelID's members for viewerID
// (0 is an unconstrained caller), in order of principal id: at most limit of
// them, after the id after. more says that others follow. Whoever may not mute
// there is ErrManagerRefused.
//
// It is the list of whom UnmuteInVoice will unmute: somebody who left the
// channel is not in it, though their mute stands, and is again when they come
// back. A manager is told the name of a principal they may not know as
// "hidden-<id>", as in the list of bans: the manager of a lobby may mute in
// its temporary rooms without being in them.
func (s *Store) ListVoiceMutes(ctx context.Context, channelID, viewerID, after int64, limit int) (mutes []VoiceMute, more bool, err error) {
	standing, err := voiceMuteActorTx(ctx, s.db, channelID, viewerID)
	if err != nil {
		return nil, false, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT v.principal_id, p.name, v.created_by, v.created_at
		 FROM channel_voice_mutes v
		 JOIN principals p ON p.id = v.principal_id
		 JOIN `+liveMembers+` m ON m.channel_id = v.channel_id AND m.principal_id = v.principal_id
		 WHERE v.channel_id = ? AND v.principal_id > ? ORDER BY v.principal_id ASC LIMIT ?`,
		channelID, after, limit+1) // #nosec G202 -- a fixed fragment only; every value is an argument
	if err != nil {
		return nil, false, fmt.Errorf("store: list the voice mutes of channel %d: %w", channelID, err)
	}
	mutes = []VoiceMute{}
	for rows.Next() {
		var m VoiceMute
		var by sql.NullInt64
		var at int64
		if err := rows.Scan(&m.PrincipalID, &m.Name, &by, &at); err != nil {
			_ = rows.Close()
			return nil, false, fmt.Errorf("store: list the voice mutes of channel %d: %w", channelID, err)
		}
		m.CreatedBy, m.CreatedAt = by.Int64, time.UnixMilli(at)
		mutes = append(mutes, m)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, false, fmt.Errorf("store: list the voice mutes of channel %d: %w", channelID, err)
	}
	if more = len(mutes) > limit; more {
		mutes = mutes[:limit]
	}
	if standing != standingManager {
		return mutes, more, nil
	}
	seeAll, err := permittedTx(ctx, s.db, viewerID, schema.PermSeeMemberDirectory)
	if err != nil {
		return nil, false, err
	}
	for i := range mutes {
		known, err := mayKnowTx(ctx, s.db, viewerID, mutes[i].PrincipalID, seeAll)
		if err != nil {
			return nil, false, err
		}
		if !known {
			mutes[i].Name = fmt.Sprintf("hidden-%d", mutes[i].PrincipalID)
		}
	}
	return mutes, more, nil
}
