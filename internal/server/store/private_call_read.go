package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// CurrentPrivateCall is the participant's non-terminal attempt, if any.
//
// It reads in a deferred, read-only transaction and takes no write lock
// (issue #2917). In WAL mode that transaction reads one committed state of
// every table, so the credential check, the held call and the directory check
// agree with each other: a transition committing meanwhile is seen whole or
// not at all, never half written. The clock is read after the snapshot opens,
// as the locked read takes it after the lock, so nothing the snapshot holds
// is later than TakenAt.
//
// The one thing a read cannot do is commit a server event the call is owed
// (a ring or join deadline passed, the grace ran out, or access was lost):
// refreshPrivateCall writes it. When the snapshot finds such a call, it is
// abandoned and the read runs again under IMMEDIATE (currentPrivateCallLocked),
// which commits the event and answers exactly as the read always did. That is
// rare (once per lapse; the next read finds the call ended), so the
// steady-state read of reconnects and push wakes never takes the write lock.
func (s *Store) CurrentPrivateCall(ctx context.Context, actor PrivateCallActor, clock func() time.Time) (schema.PrivateCallSnapshotV1, error) {
	out, settled, err := s.currentPrivateCallRead(ctx, actor, clock)
	if err != nil || settled {
		return out, err
	}
	return s.currentPrivateCallLocked(ctx, actor, clock)
}

// currentPrivateCallRead is CurrentPrivateCall in a read-only transaction.
// settled is false when the held call is owed a server event, which only the
// locked read can commit; out is then empty and must not be used.
func (s *Store) currentPrivateCallRead(ctx context.Context, actor PrivateCallActor, clock func() time.Time) (out schema.PrivateCallSnapshotV1, settled bool, err error) {
	out = schema.PrivateCallSnapshotV1{Schema: schema.PrivateCallSnapshotSchemaV1}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, false, err
	}
	defer func() { _ = tx.Rollback() }()
	// The first read opens the snapshot; the clock is read after it.
	c, err := privateCallHeldBy(ctx, tx, actor.PrincipalID)
	held := err == nil
	if err != nil && !errors.Is(err, ErrPrivateCallNotFound) {
		return out, false, err
	}
	now := clock().Truncate(time.Millisecond)
	out.TakenAt = schema.NewTimestamp(now)
	if live, err := privateCallRequestLive(ctx, tx, actor, now); err != nil {
		return out, false, err
	} else if !live {
		return out, true, ErrPrivateCallNotFound
	}
	if !held || c.State.Terminal() {
		return out, true, nil
	}
	allowed, err := privateCallStillAllowed(ctx, tx, c, now)
	if err != nil {
		return out, false, err
	}
	if !allowed || privateCallDeadlineEvent(c, now) != "" {
		return schema.PrivateCallSnapshotV1{}, false, nil
	}
	known, err := dmMayKnowTx(ctx, tx, actor.PrincipalID, c.peer(actor.PrincipalID))
	if !known || err != nil {
		return out, err == nil, err
	}
	doc := c.view(actor)
	out.Call = &doc
	return out, true, nil
}

// currentPrivateCallLocked is CurrentPrivateCall under SQLite's write lock,
// for a held call owed a server event: livePrivateCallHeldBy commits it.
func (s *Store) currentPrivateCallLocked(ctx context.Context, actor PrivateCallActor, clock func() time.Time) (schema.PrivateCallSnapshotV1, error) {
	out := schema.PrivateCallSnapshotV1{Schema: schema.PrivateCallSnapshotSchemaV1}
	err := s.withPrivateCallTx(ctx, func(tx execer) error {
		now := clock().Truncate(time.Millisecond)
		out.TakenAt = schema.NewTimestamp(now)
		if live, err := privateCallRequestLive(ctx, tx, actor, now); err != nil {
			return err
		} else if !live {
			return ErrPrivateCallNotFound
		}
		c, err := livePrivateCallHeldBy(ctx, tx, actor.PrincipalID, now)
		if c.ID == "" || err != nil {
			return err
		}
		known, err := dmMayKnowTx(ctx, tx, actor.PrincipalID, c.peer(actor.PrincipalID))
		if !known || err != nil {
			return err
		}
		doc := c.view(actor)
		out.Call = &doc
		return nil
	})
	return out, err
}

// ListPrivateCalls returns a participant's finished attempts in the pair.
// The cursor is the opaque ID of a visible history entry in this pair.
func (s *Store) ListPrivateCalls(ctx context.Context, conversationID int64, actor PrivateCallActor, cursor string, now time.Time) (schema.ListPrivateCallsResponseV1, error) {
	out := schema.ListPrivateCallsResponseV1{Calls: make([]schema.PrivateCallV1, 0)}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	if live, err := privateCallRequestLive(ctx, tx, actor, now); err != nil {
		return out, err
	} else if !live {
		return out, ErrPrivateCallPair
	}
	// History is a read of the pair: the conversation must be visible to
	// this person and its peer known to them, the same lookup as an invite
	// (a read needs no contact eligibility, only standing and the pair).
	if _, err := privateCallPairTx(ctx, tx, actor.PrincipalID, conversationID); err != nil {
		return out, err
	}
	rows, err := privateCallHistoryRows(ctx, tx, conversationID, actor.PrincipalID, cursor)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if len(out.Calls) == schema.MaxPrivateCallHistoryPage {
			out.NextCursor = out.Calls[len(out.Calls)-1].ID
			break
		}
		c, err := scanPrivateCall(rows)
		if err != nil {
			return out, err
		}
		out.Calls = append(out.Calls, c.view(actor))
	}
	return out, rows.Err()
}

func privateCallHistoryRows(ctx context.Context, tx execer, conversationID, principalID int64, cursor string) (*sql.Rows, error) {
	const visible = `c.conversation_id = ? AND ? IN (c.caller, c.callee) AND c.ended_at IS NOT NULL
		AND c.state <> 'unavailable' AND (c.state <> 'missed' OR c.callee = ?)`
	var created int64
	if cursor != "" {
		err := tx.QueryRowContext(ctx, `SELECT c.created_at FROM private_calls c WHERE `+visible+` AND c.id = ?`,
			conversationID, principalID, principalID, cursor).Scan(&created)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrPrivateCallCursor
		}
		if err != nil {
			return nil, err
		}
	}
	return tx.QueryContext(ctx, `SELECT `+privateCallColumns+` FROM private_calls c WHERE `+visible+`
		AND (? = '' OR (c.created_at, c.id) < (?, ?))
		ORDER BY c.created_at DESC, c.id DESC LIMIT ?`,
		conversationID, principalID, principalID, cursor, created, cursor, schema.MaxPrivateCallHistoryPage+1)
}
