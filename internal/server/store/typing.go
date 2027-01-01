package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/njdaniel/conch/pkg/schema"
)

// Typing signals (issue #1829), of people and agents alike. Nothing here
// writes: both functions run in a read transaction that is always rolled back,
// and no row says that anyone was writing.
//
// They answer from the rules a post is held to and nothing of their own: the
// membership check, the audience resolution (resolveAudienceTx, replyRootTx,
// replyAudienceTx) and the write guard (channelWriteTx) are the ones the
// insert transactions use. A signal can so be refused only as the post would
// be, and can reach only whom the post would.

// TypingDraft is the message someone is writing, as far as a typing signal
// may know it: where it would go, never what it says.
type TypingDraft struct {
	ChannelID int64
	AuthorID  int64
	// Audience is the normalized audience the message would be posted with,
	// or nil for the whole channel or a reply.
	Audience *schema.Audience
	// ThreadRootID is the message it would reply to, or 0. A reply takes its
	// root's audience, so Audience is nil then.
	ThreadRootID int64
}

// typingAudienceTx is who d would reach if it were posted now: scoped is false
// for everyone who may read the channel, and otherwise recipients lists them,
// the author included. An author who may not post it gets the error the insert
// would give.
func typingAudienceTx(ctx context.Context, tx execer, d TypingDraft) (recipients []int64, scoped bool, err error) {
	member, err := isChannelMemberTx(ctx, tx, d.ChannelID, d.AuthorID)
	if err != nil {
		return nil, false, err
	}
	if !member {
		return nil, false, ErrNotChannelMember
	}
	var audience schema.Audience
	switch {
	case d.ThreadRootID != 0 && d.Audience != nil:
		return nil, false, fmt.Errorf("%w: a reply takes its root's audience", ErrInvalidAudience)
	case d.ThreadRootID != 0:
		kind, rootNet, err := replyRootTx(ctx, tx, d.ChannelID, Reader{Scoped: true, PrincipalID: d.AuthorID}, d.ThreadRootID)
		if err != nil {
			return nil, false, err
		}
		if kind.Valid {
			scoped = true
			if audience, recipients, err = replyAudienceTx(ctx, tx, d.ChannelID, d.AuthorID, d.ThreadRootID, kind, rootNet); err != nil {
				return nil, false, err
			}
		}
	case d.Audience != nil:
		scoped = true
		if audience, recipients, err = resolveAudienceTx(ctx, tx, d.ChannelID, d.AuthorID, *d.Audience); err != nil {
			return nil, false, err
		}
	}
	if err := channelWriteTx(ctx, tx, d.ChannelID, d.AuthorID, PostingAuthenticated, scopedPostPermission(audience)); err != nil {
		return nil, false, err
	}
	return recipients, scoped, nil
}

// TypingAudience checks that d.AuthorID could post d now and returns whom it
// would reach: scoped is false for the channel's readers, and otherwise
// recipients lists them. A refusal is the insert's own error (see
// InsertScopedMessage and InsertReplyMessage).
func (s *Store) TypingAudience(ctx context.Context, d TypingDraft) (recipients []int64, scoped bool, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		recipients, scoped, err = typingAudienceTx(ctx, tx, d)
		return err
	})
	return recipients, scoped, err
}

// typingReaderSQL finds readerID as someone who may read a new message of
// the channel now: a current member, enabled, and, for a guest, with a
// history bound. A new message is after every bound, and a guest
// without one reads nothing (withinHistoryBound). A disabled author is not
// writing: a post would have been refused before it reached the store. It
// takes the channel, the reader's id and the author's.
const typingReaderSQL = `SELECT 1 FROM ` + liveMembers + ` c
	 JOIN principals p ON p.id = c.principal_id
	 WHERE c.channel_id = ? AND c.principal_id = ? AND p.disabled_at IS NULL
	   AND EXISTS (SELECT 1 FROM principals a WHERE a.id = ? AND a.disabled_at IS NULL)
	   AND (c.history_after IS NOT NULL
	        OR NOT EXISTS (SELECT 1 FROM guest_visits g WHERE g.principal_id = p.id AND g.state = 'active'))`

// TypingReaches reports whether reader may be told, now, that d is being
// written: whether they would be sent d if it were posted at this moment. It
// is asked for each subscriber when the frame is about to be sent, so someone
// who lost the channel, the net or the thread since the signal is told
// nothing, nor is anyone once the author has lost the place they write in. An
// agent author's manifest is checked at the signal only: one that loses the
// right to post a moment later may still be shown, for at most one expiry, and
// only to the draft's own audience. The author is never told of their own.
// That an agent's manifest still lets it read the channel is the socket's to
// check (stillMember), as for every other frame.
func (s *Store) TypingReaches(ctx context.Context, d TypingDraft, reader Reader) (bool, error) {
	if !reader.Scoped || reader.PrincipalID <= 0 || reader.PrincipalID == d.AuthorID {
		return false, nil
	}
	reaches := false
	err := s.withReadTx(ctx, func(tx execer) error {
		var one int
		switch err := tx.QueryRowContext(ctx, typingReaderSQL, d.ChannelID, reader.PrincipalID, d.AuthorID).Scan(&one); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("store: check the reader of a typing signal in channel %d: %w", d.ChannelID, err)
		}
		recipients, scoped, err := typingAudienceTx(ctx, tx, d)
		switch {
		case typingRefused(err):
			return nil
		case err != nil:
			return err
		case scoped && !slices.Contains(recipients, reader.PrincipalID):
			return nil
		}
		// A reply is shown in its thread, so the reader must see the root:
		// a guest does not see a thread from before their visit.
		if d.ThreadRootID != 0 {
			switch _, _, err := replyRootTx(ctx, tx, d.ChannelID, reader, d.ThreadRootID); {
			case errors.Is(err, ErrThreadNotFound):
				return nil
			case err != nil:
				return err
			}
		}
		reaches = true
		return nil
	})
	return reaches, err
}

// typingRefused reports whether err says that the author may not post the
// draft, as against that the store could not tell.
func typingRefused(err error) bool {
	for _, refusal := range []error{
		ErrNotChannelMember, ErrThreadNotFound, ErrNetNotFound, ErrNetMonitorOnly, ErrInvalidAudience,
		ErrChannelArchived, ErrChannelAnnouncementOnly, ErrAgentMayNotAct,
	} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}
