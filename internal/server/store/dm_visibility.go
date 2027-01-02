package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The visibility rule of direct messages (issue #2017, ADR-017 Decisions 1, 3
// and 12), and the only file that reads their rows.
//
// A conversation is visible to a viewer when all of these hold, in the one
// condition dmVisibleCond:
//
//   - the viewer is one of the two principals of the pair. Nobody else sees
//     it, whatever their role: an operator, an owner or a member of every
//     channel has no exemption, and a conversation id guessed by a stranger
//     is ErrDMNotFound, as one that does not exist;
//   - the viewer stands: a human principal, enabled, and not a guest
//     (dmStandingCond). Disabling a principal hides its conversations from
//     it and keeps them, so enabling it again resumes them, as for whispers
//     (audience.go);
//   - the conversation has been opened by the viewer or has a message. A pair
//     the other person opened and never wrote in is empty: nothing in it
//     tells the viewer it exists, not a list row, not a fetch by id.
//
// Every statement below that reads a conversation, a message, a revision, a
// removal, the search index, a file or a read mark of a conversation embeds
// dmVisibleCond or runs after dmViewTx, which is the same condition as a
// statement. TestOnlyDMVisibilityGoReadsDMRows (dm_guard_test.go) keeps the
// reads of those tables in this file, as TestOnlyAudienceGoReadsMessageRows
// does for channel messages. dm.go writes, and asks this file for what it
// needs to know first and for the row it changed.
//
// Whether the viewer may *contact* the other person (blocks, preferences,
// switches, mutual visibility) is not visibility and is not here: it is
// dmContactTx in dm_policy.go. Reading retained history needs standing and
// membership only, so a block, a switch or a pair that stops sharing a
// channel on a hide_members server leaves what was said readable.

// ErrDMNotFound is every refusal to show a conversation, a message or a file
// of one: no such conversation, the viewer is not one of its pair, the
// viewer does not stand, the conversation is empty and the viewer never
// opened it, or the file is not the viewer's to read. One error, so the
// answer never says which.
var ErrDMNotFound = errors.New("store: direct message conversation not found")

// dmStandingCond holds when the viewer is a human, enabled, and not a
// guest with an active or ended visit. A guest who converted to a member
// stands. The format takes a fixed SQL expression for the viewer.
const dmStandingCond = `EXISTS (SELECT 1 FROM principals sp WHERE sp.id = %[1]s
	AND sp.kind = 'human' AND sp.disabled_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM guest_visits sg WHERE sg.principal_id = sp.id AND sg.state <> 'converted'))`

// dmVisibleCond is the whole rule, over a dm_conversations row aliased c and
// the viewer as parameter ?1.
var dmVisibleCond = dmVisibleSQL("c", "?1")

func dmVisibleSQL(conversation, viewer string) string {
	return fmt.Sprintf(`(%[1]s.lo = %[2]s OR %[1]s.hi = %[2]s) AND %[3]s
	AND (EXISTS (SELECT 1 FROM dm_viewer_state vs0 WHERE vs0.conversation_id = %[1]s.id AND vs0.principal_id = %[2]s)
	  OR EXISTS (SELECT 1 FROM direct_messages vm0 WHERE vm0.conversation_id = %[1]s.id))`, conversation, viewer, fmt.Sprintf(dmStandingCond, viewer))
}

// dmViewerStandsTx reports whether principalID stands (dmStandingCond).
func dmViewerStandsTx(ctx context.Context, q execer, principalID int64) (bool, error) {
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT `+fmt.Sprintf(dmStandingCond, "?1"), principalID).Scan(&ok); err != nil {
		return false, fmt.Errorf("store: read standing of principal %d: %w", principalID, err)
	}
	return ok, nil
}

// dmRow is a conversation row the viewer may see.
type dmRow struct {
	id, lo, hi int64
	createdAt  time.Time
}

// peer is the participant who is not viewer.
func (r dmRow) peer(viewer int64) int64 {
	if r.lo == viewer {
		return r.hi
	}
	return r.lo
}

// dmViewTx is the one function every DM read goes through: the conversation
// convID as viewer may see it, or ErrDMNotFound.
func dmViewTx(ctx context.Context, q execer, viewer, convID int64) (dmRow, error) {
	var r dmRow
	var at int64
	err := q.QueryRowContext(ctx,
		`SELECT c.id, c.lo, c.hi, c.created_at FROM dm_conversations c WHERE c.id = ?2 AND `+dmVisibleCond,
		viewer, convID).Scan(&r.id, &r.lo, &r.hi, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return dmRow{}, ErrDMNotFound
	}
	if err != nil {
		return dmRow{}, fmt.Errorf("store: read conversation %d: %w", convID, err)
	}
	r.createdAt = time.UnixMilli(at)
	return r, nil
}

// dmPairTx finds the conversation of viewer and peer, or returns 0. OpenDM
// first looks up only a pair the viewer can see. It may reuse an invisible
// pair after checking contact eligibility, and makes it visible before reading it.
func dmPairTx(ctx context.Context, q execer, viewer, peer int64, visibleOnly bool) (int64, error) {
	lo, hi := min(viewer, peer), max(viewer, peer)
	var id int64
	err := q.QueryRowContext(ctx, `SELECT c.id FROM dm_conversations c WHERE c.lo = ?2 AND c.hi = ?3
		AND (NOT ?4 OR (`+dmVisibleCond+`))`, viewer, lo, hi, visibleOnly).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: find the conversation of %d and %d: %w", lo, hi, err)
	}
	return id, nil
}

// dmReadTx runs fn in one read-only transaction, so a conversation, its
// messages and the counts about them are one snapshot.
func (s *Store) dmReadTx(ctx context.Context, fn func(tx execer) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("store: begin read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

// DMConversation is a conversation as one of its participants sees it. The
// pair is the same for both; State, LastReadID and Unread are the viewer's.
type DMConversation struct {
	ID     int64
	Lo, Hi int64
	PeerID int64
	// PeerFormer is true when the viewer is shown the peer as a former member,
	// with no name: the peer is no longer an active identity and the viewer
	// may no longer know it (dmPeerFormerTx). An enabled peer is never former.
	PeerFormer bool
	// PeerName is the peer's current display name; empty when PeerFormer.
	// Filled by the reads below, never by an open's side effects.
	PeerName string
	// CreatedAt is when the conversation first became visible to the peer:
	// the time of its first message. It is zero until there is one; an open
	// never sets it, so it tells nothing about who opened first.
	CreatedAt time.Time
	// Revision is the conversation's change counter: 0 until the first
	// message, then the number of messages, edits and removals so far (the
	// revision of the latest one).
	Revision int64
	// State is the viewer's own archive/hide state; open when never set.
	State schema.DMState
	// HasViewerState reports whether the viewer has a persisted state row.
	HasViewerState bool
	// LastMessageID is the newest message's id, 0 when there is none, and
	// LastMessageAt when it was posted (zero when there is none). A removed
	// message still counts: its tombstone keeps its place.
	LastMessageID int64
	LastMessageAt time.Time
	LastReadID    int64
	Unread        int
}

// dmSelectConversation reads one conversation's per-viewer columns; ?1 is the
// viewer and ?2 the conversation.
const dmSelectConversation = `SELECT c.id, c.lo, c.hi, COALESCE(fm.created_at, 0), COALESCE(vs.state, 'open'), vs.principal_id IS NOT NULL,
	COALESCE(lm.sequence, 0), COALESCE(lm.created_at, 0), COALESCE(rm.last_read_id, 0),
	COALESCE((SELECT MAX(revision) FROM direct_messages WHERE conversation_id = c.id), 0)
	FROM dm_conversations c
	LEFT JOIN direct_messages fm ON fm.id = (SELECT id FROM direct_messages WHERE conversation_id = c.id ORDER BY sequence LIMIT 1)
	LEFT JOIN direct_messages lm ON lm.id = (SELECT id FROM direct_messages WHERE conversation_id = c.id ORDER BY sequence DESC LIMIT 1)
	LEFT JOIN dm_viewer_state vs ON vs.conversation_id = c.id AND vs.principal_id = ?1
	LEFT JOIN dm_read_marks rm ON rm.conversation_id = c.id AND rm.principal_id = ?1`

func scanDMConversation(row interface{ Scan(...any) error }, viewer int64) (DMConversation, error) {
	var c DMConversation
	var created, lastAt int64
	var state string
	if err := row.Scan(&c.ID, &c.Lo, &c.Hi, &created, &state, &c.HasViewerState, &c.LastMessageID, &lastAt, &c.LastReadID, &c.Revision); err != nil {
		return DMConversation{}, err
	}
	if c.Revision > 0 {
		c.CreatedAt = time.UnixMilli(created)
	}
	c.State = schema.DMState(state)
	if c.LastMessageID > 0 {
		c.LastMessageAt = time.UnixMilli(lastAt)
	}
	c.PeerID = c.Lo
	if c.Lo == viewer {
		c.PeerID = c.Hi
	}
	return c, nil
}

// dmUnreadTx counts, up to schema.MaxUnreadCount, the messages of convID after
// afterID that viewer did not write and that stand (a removed message is not
// unread). The caller has run dmViewTx.
func dmUnreadTx(ctx context.Context, q execer, convID, viewer, afterID int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM direct_messages m
		WHERE m.conversation_id = ? AND m.sequence > ? AND m.author_id <> ?
		  AND NOT EXISTS (SELECT 1 FROM direct_message_removals r WHERE r.message_id = m.id)
		LIMIT ?)`, convID, afterID, viewer, schema.MaxUnreadCount).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count unread in conversation %d: %w", convID, err)
	}
	return n, nil
}

// dmConversationTx is the conversation convID as viewer sees it, or
// ErrDMNotFound.
func dmConversationTx(ctx context.Context, q execer, viewer, convID int64) (DMConversation, error) {
	c, err := dmUncountedTx(ctx, q, viewer, convID)
	if err != nil {
		return DMConversation{}, err
	}
	if c.Unread, err = dmUnreadTx(ctx, q, convID, viewer, c.LastReadID); err != nil {
		return DMConversation{}, err
	}
	return c, nil
}

// dmUncountedTx is dmConversationTx without the unread count, which costs the
// most: for a caller that needs only whether viewer sees the conversation, and
// under which name.
func dmUncountedTx(ctx context.Context, q execer, viewer, convID int64) (DMConversation, error) {
	if _, err := dmViewTx(ctx, q, viewer, convID); err != nil {
		return DMConversation{}, err
	}
	c, err := scanDMConversation(q.QueryRowContext(ctx, dmSelectConversation+` WHERE c.id = ?2`, viewer, convID), viewer)
	if err != nil {
		return DMConversation{}, fmt.Errorf("store: read conversation %d: %w", convID, err)
	}
	if err = dmFillPeerTx(ctx, q, viewer, &c); err != nil {
		return DMConversation{}, err
	}
	return c, nil
}

// dmFillPeerTx sets c.PeerFormer and, for a peer who is not former, c.PeerName.
// The name goes through the directory's rule (knownPrincipalsSQL) like every
// name shown to a member, with one exception that is not a leak: once a
// message exists, the peer keeps their name even on a hide-members server that
// no longer shows them to the viewer (ADR-017 Decision 11, as dmPeerFormerTx).
// An empty conversation needed the peer to be known when it was opened; if
// they no longer are, it shows no name rather than one the viewer may not see.
func dmFillPeerTx(ctx context.Context, q execer, viewer int64, c *DMConversation) (err error) {
	if c.PeerFormer, err = dmPeerFormerTx(ctx, q, viewer, c.PeerID); err != nil || c.PeerFormer {
		return err
	}
	seeAll, err := permittedTx(ctx, q, viewer, schema.PermSeeMemberDirectory)
	if err != nil {
		return err
	}
	cond, args, _ := knownPrincipalsSQL(viewer, seeAll)
	switch err := q.QueryRowContext(ctx,
		`SELECT p.name FROM principals p WHERE p.id = ? AND (? OR (`+cond+`))`, // #nosec G202 -- every fragment is a constant
		append([]any{c.PeerID, c.Revision > 0}, args...)...).Scan(&c.PeerName); {
	case errors.Is(err, sql.ErrNoRows):
		c.PeerName = ""
	case err != nil:
		return fmt.Errorf("store: read the peer name of conversation %d: %w", c.ID, err)
	}
	return nil
}

// DMConversationFor returns conversation convID as viewer sees it, or
// ErrDMNotFound.
func (s *Store) DMConversationFor(ctx context.Context, viewer, convID int64) (DMConversation, error) {
	var out DMConversation
	err := s.dmReadTx(ctx, func(tx execer) (err error) {
		out, err = dmConversationTx(ctx, tx, viewer, convID)
		return err
	})
	return out, err
}

// DMFrameAllowed checks the recipient's conversation visibility and DM
// switches. For a message change from the peer, peerRevision must still be
// readable through /changes. Pass zero for a reader-private signal or an
// author's own echo. Contact policy applies when a send or edit commits.
func (s *Store) DMFrameAllowed(ctx context.Context, viewer, convID, peerRevision int64) (allowed bool, err error) {
	err = s.dmReadTx(ctx, func(tx execer) error {
		if _, err := dmViewTx(ctx, tx, viewer, convID); errors.Is(err, ErrDMNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		allowed, err = dmEnabledForTx(ctx, tx, viewer)
		if err != nil || !allowed || peerRevision == 0 {
			return err
		}
		// /changes reads the latest revision of each message, including
		// tombstones. A superseded body must not reach the peer live.
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM direct_messages WHERE conversation_id = ? AND revision = ?)`,
			convID, peerRevision).Scan(&allowed); err != nil {
			return fmt.Errorf("store: check live revision %d of conversation %d: %w", peerRevision, convID, err)
		}
		return nil
	})
	return allowed, err
}

// DMMessageFrameRecipients finds the currently eligible recipients of a
// committed message change. Each candidate goes through the same visibility
// rule as a history reader and must have DMs enabled for live delivery.
func (s *Store) DMMessageFrameRecipients(ctx context.Context, author, convID int64) ([]int64, error) {
	var recipients []int64
	err := s.dmReadTx(ctx, func(tx execer) error {
		pair, err := dmViewTx(ctx, tx, author, convID)
		if errors.Is(err, ErrDMNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, reader := range []int64{author, pair.peer(author)} {
			if _, err := dmViewTx(ctx, tx, reader, convID); errors.Is(err, ErrDMNotFound) {
				continue
			} else if err != nil {
				return err
			}
			enabled, err := dmEnabledForTx(ctx, tx, reader)
			if err != nil {
				return err
			}
			if enabled {
				recipients = append(recipients, reader)
			}
		}
		return nil
	})
	return recipients, err
}

// DMNameReader is a person whose own read of a conversation shows the name of
// the other person in it.
type DMNameReader struct {
	Reader, ConversationID int64
}

// DMNameReaders is who is owed the signal that subject's name changed (issue
// #3816): each person whose list of conversations, read now, shows that name.
// Every candidate goes through the read itself (dmUncountedTx), so nobody
// is told whom it would show no conversation or no name: not a person subject
// opened an empty conversation with, nor one who opened such a conversation
// and may no longer know subject. A conversation its reader hid is in no list,
// so its reader is left out; a block hides no name, in either direction. Live
// delivery needs DMs enabled, as for every other DM frame.
//
// listening, when not nil, says who has a socket to tell. It is asked first,
// so a person with many conversations costs reads only for the peers who are
// connected.
func (s *Store) DMNameReaders(ctx context.Context, subject int64, listening func(principalID int64) bool) ([]DMNameReader, error) {
	var out []DMNameReader
	err := s.dmReadTx(ctx, func(tx execer) error {
		candidates, err := dmPeersTx(ctx, tx, subject, listening)
		if err != nil {
			return err
		}
		for _, r := range candidates {
			c, err := dmUncountedTx(ctx, tx, r.Reader, r.ConversationID)
			if errors.Is(err, ErrDMNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if c.State == schema.DMStateHidden || c.PeerName == "" {
				continue
			}
			enabled, err := dmEnabledForTx(ctx, tx, r.Reader)
			if err != nil {
				return err
			}
			if enabled {
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}

// dmPeersTx lists the other person of each of subject's conversations, kept
// by listening. It decides nothing about who may see what.
func dmPeersTx(ctx context.Context, q execer, subject int64, listening func(int64) bool) ([]DMNameReader, error) {
	rows, err := q.QueryContext(ctx, `SELECT hi, id FROM dm_conversations WHERE lo = ?1
		UNION ALL SELECT lo, id FROM dm_conversations WHERE hi = ?1`, subject)
	if err != nil {
		return nil, fmt.Errorf("store: list the peers of %d: %w", subject, err)
	}
	defer func() { _ = rows.Close() }()
	var out []DMNameReader
	for rows.Next() {
		var r DMNameReader
		if err := rows.Scan(&r.Reader, &r.ConversationID); err != nil {
			return nil, fmt.Errorf("store: list the peers of %d: %w", subject, err)
		}
		if listening == nil || listening(r.Reader) {
			out = append(out, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list the peers of %d: %w", subject, err)
	}
	return out, nil
}

// DMListCursor is where the next page of ListDMConversations starts: the
// sort key of the last conversation of the previous one. The zero value
// starts from the top. The server wraps it in an opaque cursor; it is never
// read by a client.
type DMListCursor struct {
	// Empty is true once the page has passed into the conversations with no
	// message, which come after every one that has a message.
	Empty bool
	// At is the last conversation's last_message_at in milliseconds (unused
	// when Empty) and ID its id.
	At, ID int64
}

// IsZero reports whether c starts from the top.
func (c DMListCursor) IsZero() bool { return c == DMListCursor{} }

// ListDMConversations returns up to limit of viewer's conversations in state
// (open or archived: a hidden conversation is in no list) after cursor, in
// the order of schema.ListDMConversationsResponseV1: last_message_at
// descending (ties by id descending), then those with no message, by id
// descending. A conversation with no message is listed only for a viewer who
// opened it (the visibility rule); the other participant has none until the
// first message. A viewer who does not stand gets none.
func (s *Store) ListDMConversations(ctx context.Context, viewer int64, state schema.DMState, cursor DMListCursor, limit int) ([]DMConversation, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: list conversations: limit must be positive, got %d", limit)
	}
	if state != schema.DMStateOpen && state != schema.DMStateArchived {
		return nil, errors.New("store: list conversations: only the open and archived lists exist")
	}
	if cursor.ID < 0 || cursor.At < 0 || (cursor.Empty && cursor.At != 0) {
		return nil, errors.New("store: list conversations: a bad cursor")
	}
	var out []DMConversation
	err := s.dmReadTx(ctx, func(tx execer) (err error) {
		out, err = dmListConversationsTx(ctx, tx, viewer, state, cursor, limit)
		return err
	})
	return out, err
}

// DMSnapshotFor reads the viewer's open and archived conversations and the
// caller's DM switches in one snapshot. The extra row signals another page.
func (s *Store) DMSnapshotFor(ctx context.Context, viewer int64) (rows []DMConversation, enabled bool, err error) {
	err = s.dmReadTx(ctx, func(tx execer) (err error) {
		rows, err = dmListConversationsTx(ctx, tx, viewer, "", DMListCursor{}, schema.MaxDMSnapshotConversations+1)
		if err != nil {
			return err
		}
		enabled, err = dmEnabledForTx(ctx, tx, viewer)
		return err
	})
	return rows, enabled, err
}

// An empty state includes both open and archived conversations.
func dmListConversationsTx(ctx context.Context, tx execer, viewer int64, state schema.DMState, cursor DMListCursor, limit int) ([]DMConversation, error) {
	// ?3 is the cursor's group (0 has messages, 1 none), ?4 its time, ?5 its
	// id: the sort key is (no message, last_message_at DESC, id DESC).
	group := 0
	if cursor.Empty {
		group = 1
	}
	var out []DMConversation
	rows, err := tx.QueryContext(ctx, dmSelectConversation+` WHERE `+dmVisibleCond+`
			AND COALESCE(vs.state, 'open') <> 'hidden' AND (?2 = '' OR COALESCE(vs.state, 'open') = ?2)
			AND (?3 = 0 AND ?4 = 0 AND ?5 = 0
			  OR (lm.id IS NULL) > ?3
			  OR (lm.id IS NULL) = ?3 AND (?3 = 1 AND c.id < ?5
			       OR ?3 = 0 AND (lm.created_at < ?4 OR lm.created_at = ?4 AND c.id < ?5)))
			ORDER BY lm.id IS NULL, lm.created_at DESC, c.id DESC LIMIT ?6`,
		viewer, string(state), group, cursor.At, cursor.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list conversations of %d: %w", viewer, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		c, err := scanDMConversation(rows, viewer)
		if err != nil {
			return nil, fmt.Errorf("store: list conversations of %d: %w", viewer, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list conversations of %d: %w", viewer, err)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Unread, err = dmUnreadTx(ctx, tx, out[i].ID, viewer, out[i].LastReadID); err != nil {
			return nil, err
		}
		if err = dmFillPeerTx(ctx, tx, viewer, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// CursorAfter is the cursor that continues a list after c.
func (c DMConversation) CursorAfter() DMListCursor {
	if c.LastMessageID == 0 {
		return DMListCursor{Empty: true, ID: c.ID}
	}
	return DMListCursor{At: c.LastMessageAt.UnixMilli(), ID: c.ID}
}

// DMMessage is one message of a conversation as its viewer reads it: a
// removed one is the tombstone, with the author's removal body, no files and
// no edit time.
type DMMessage struct {
	// ID is the message sequence number within ConversationID.
	ID             int64
	ConversationID int64
	AuthorID       int64
	Body           string
	FileIDs        []int64
	CreatedAt      time.Time
	// EditedAt is zero for a message never edited, and for a removed one.
	EditedAt time.Time
	Removed  bool
	// ClientNonce is the nonce the author sent it with, set only on the
	// author's own copies: the peer's never carry it.
	ClientNonce string
	// Revision is the conversation's revision at this copy's latest change:
	// its send, its latest edit or its removal.
	Revision int64
}

// dmMessageColumns selects what a DMMessage is made of from direct_messages m
// left-joined to direct_message_removals r. The original body and edit time
// of a removed message are not selected, so no code path can hand them out.
const dmMessageColumns = `m.id, m.sequence, m.conversation_id, m.author_id,
	CASE WHEN r.message_id IS NULL THEN m.body ELSE '' END, m.created_at,
	CASE WHEN r.message_id IS NULL THEN m.edited_at END,
	r.message_id IS NOT NULL, m.client_nonce, m.revision`

const dmMessageFrom = ` FROM direct_messages m LEFT JOIN direct_message_removals r ON r.message_id = m.id`

// scanDMMessagesTx reads the rows of a statement selecting dmMessageColumns,
// projects them for viewer and loads their files. It closes rows.
func scanDMMessagesTx(ctx context.Context, q execer, rows *sql.Rows, viewer int64) ([]DMMessage, error) {
	defer func() { _ = rows.Close() }()
	var msgs []DMMessage
	byRowID := map[int64]int{}
	rowIDs := []any{}
	for rows.Next() {
		var m DMMessage
		var rowID, created int64
		var edited sql.NullInt64
		if err := rows.Scan(&rowID, &m.ID, &m.ConversationID, &m.AuthorID, &m.Body, &created, &edited, &m.Removed, &m.ClientNonce, &m.Revision); err != nil {
			return nil, err
		}
		m.CreatedAt = time.UnixMilli(created)
		if m.Removed {
			m.Body = schema.MessageRemovedByAuthorBody
		} else if edited.Valid {
			m.EditedAt = time.UnixMilli(edited.Int64)
		}
		if !m.Removed {
			byRowID[rowID] = len(msgs)
			rowIDs = append(rowIDs, rowID)
		}
		if m.AuthorID != viewer {
			m.ClientNonce = ""
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(rowIDs) == 0 {
		return msgs, nil
	}
	frows, err := q.QueryContext(ctx, `SELECT message_id, sequence FROM dm_files WHERE message_id IN (?`+strings.Repeat(",?", len(rowIDs)-1)+`)
		ORDER BY message_id, position, id`, rowIDs...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = frows.Close() }()
	for frows.Next() {
		var rowID, fid int64
		if err := frows.Scan(&rowID, &fid); err != nil {
			return nil, err
		}
		i := byRowID[rowID]
		msgs[i].FileIDs = append(msgs[i].FileIDs, fid)
	}
	return msgs, frows.Err()
}

// dmMessageTx reads message messageID of conversation convID as viewer reads
// it, or ErrMessageNotFound; the caller has run dmViewTx.
func dmMessageTx(ctx context.Context, q execer, convID, viewer, messageID int64) (DMMessage, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+dmMessageColumns+dmMessageFrom+` WHERE m.conversation_id = ? AND m.sequence = ?`, convID, messageID)
	if err != nil {
		return DMMessage{}, fmt.Errorf("store: read message %d: %w", messageID, err)
	}
	msgs, err := scanDMMessagesTx(ctx, q, rows, viewer)
	if err != nil {
		return DMMessage{}, fmt.Errorf("store: read message %d: %w", messageID, err)
	}
	if len(msgs) != 1 {
		return DMMessage{}, ErrMessageNotFound
	}
	return msgs[0], nil
}

// DMMessageFor returns one message of conversation convID as viewer reads it:
// ErrDMNotFound when viewer may not see the conversation, ErrMessageNotFound
// when it has no such message.
func (s *Store) DMMessageFor(ctx context.Context, viewer, convID, messageID int64) (DMMessage, error) {
	var out DMMessage
	err := s.dmReadTx(ctx, func(tx execer) (err error) {
		if _, err = dmViewTx(ctx, tx, viewer, convID); err != nil {
			return err
		}
		out, err = dmMessageTx(ctx, tx, convID, viewer, messageID)
		return err
	})
	return out, err
}

// Translation of direct messages (issue #2838, chat-translation.md §4.4).

// dmTranslationSourceTx reads one message as viewer may have it translated,
// or ErrMessageNotFound: also for a conversation viewer may not see. A
// removed message, and viewer's own, is there and not translatable, without
// its text.
func dmTranslationSourceTx(ctx context.Context, q execer, viewer, convID, messageID int64) (TranslationSource, error) {
	if _, err := dmViewTx(ctx, q, viewer, convID); errors.Is(err, ErrDMNotFound) {
		return TranslationSource{}, ErrMessageNotFound
	} else if err != nil {
		return TranslationSource{}, err
	}
	return dmTranslationRowTx(ctx, q, viewer, convID, messageID)
}

// dmTranslationRowTx reads the message; the caller has run dmViewTx. A
// message is never translatable for its author: the cache would tell them
// whether the other person had it translated, and so read it, and read marks
// are private. So only one person can ever ask for a given message.
func dmTranslationRowTx(ctx context.Context, q execer, viewer, convID, messageID int64) (TranslationSource, error) {
	src := TranslationSource{ID: messageID}
	err := q.QueryRowContext(ctx, `SELECT m.id, CASE WHEN r.message_id IS NULL AND m.author_id <> ? THEN m.body ELSE '' END,
		COALESCE(CASE WHEN r.message_id IS NULL THEN m.edited_at END, m.created_at), r.message_id IS NULL AND m.author_id <> ?`+
		dmMessageFrom+` WHERE m.conversation_id = ? AND m.sequence = ?`, viewer, viewer, convID, messageID).
		Scan(&src.CacheID, &src.Body, &src.Revision, &src.Translatable)
	if errors.Is(err, sql.ErrNoRows) {
		return TranslationSource{}, ErrMessageNotFound
	}
	if err != nil {
		return TranslationSource{}, fmt.Errorf("store: read a direct message for translation: %w", err)
	}
	return src, nil
}

// DMTranslationSources reads each of ids in convID as viewer may see it now,
// in one read transaction: ErrDMNotFound when viewer may not see the
// conversation; an id it does not have is missing from the answer. enabled is
// that the server's DM switch and the viewer's own are on (DMFrameAllowed's
// rule): while one is off the history still reads, and nothing of it is sent
// to a provider or pushed.
func (s *Store) DMTranslationSources(ctx context.Context, viewer, convID int64, ids []int64) (sources map[int64]TranslationSource, enabled bool, err error) {
	sources = make(map[int64]TranslationSource, len(ids))
	err = s.dmReadTx(ctx, func(tx execer) error {
		if _, err := dmViewTx(ctx, tx, viewer, convID); err != nil {
			return err
		}
		if enabled, err = dmEnabledForTx(ctx, tx, viewer); err != nil {
			return err
		}
		for _, id := range ids {
			src, err := dmTranslationRowTx(ctx, tx, viewer, convID, id)
			if errors.Is(err, ErrMessageNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			sources[id] = src
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return sources, enabled, nil
}

// dmTranslationCurrent holds while the direct message with a row id is at a
// revision and not removed: the condition of a conditional cache write
// (translationWriteCond), which hands nothing to anyone.
const dmTranslationCurrent = `EXISTS (SELECT 1 FROM direct_messages m
		 WHERE m.id = ? AND COALESCE(m.edited_at, m.created_at) = ?
		   AND NOT EXISTS (SELECT 1 FROM direct_message_removals r WHERE r.message_id = m.id))`

// ErrDMHistoryCursor covers a message ID the requested conversation has not issued.
var ErrDMHistoryCursor = errors.New("store: direct message cursor is not in the requested conversation")

// dmMessageCursorTx checks an anchor after the caller has run dmViewTx.
func dmMessageCursorTx(ctx context.Context, q execer, convID, messageID int64) error {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM direct_messages WHERE conversation_id = ? AND sequence = ?)`,
		convID, messageID).Scan(&found)
	if err != nil {
		return fmt.Errorf("store: check message cursor in conversation %d: %w", convID, err)
	}
	if !found {
		return ErrDMHistoryCursor
	}
	return nil
}

// ListDMMessagesPage returns up to limit messages of conversation convID as
// viewer reads them, in the direction of page (the channel MessagePage's
// rules: After with ascending reads, Before with newest-first ones), or
// ErrDMNotFound. A nonzero cursor must be the id of a message in the same
// conversation. Tombstones remain valid anchors.
func (s *Store) ListDMMessagesPage(ctx context.Context, viewer, convID int64, page MessagePage, limit int) ([]DMMessage, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: list direct messages: limit must be positive, got %d", limit)
	}
	if (page.NewestFirst && page.After != 0) || (!page.NewestFirst && page.Before != 0) {
		return nil, errors.New("store: list direct messages: after goes with ascending reads and before with newest-first ones")
	}
	if page.After < 0 || page.Before < 0 {
		return nil, errors.New("store: list direct messages: a cursor is never negative")
	}
	before := page.Before
	if before == 0 {
		before = math.MaxInt64
	}
	order := "ASC"
	if page.NewestFirst {
		order = "DESC"
	}
	var out []DMMessage
	err := s.dmReadTx(ctx, func(tx execer) error {
		if _, err := dmViewTx(ctx, tx, viewer, convID); err != nil {
			return err
		}
		if anchor := max(page.After, page.Before); anchor != 0 {
			if err := dmMessageCursorTx(ctx, tx, convID, anchor); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+dmMessageColumns+dmMessageFrom+
			` WHERE m.conversation_id = ? AND m.sequence > ? AND m.sequence < ? ORDER BY m.sequence `+order+` LIMIT ?`,
			convID, page.After, before, limit)
		if err != nil {
			return fmt.Errorf("store: list messages of conversation %d: %w", convID, err)
		}
		if out, err = scanDMMessagesTx(ctx, tx, rows, viewer); err != nil {
			return fmt.Errorf("store: list messages of conversation %d: %w", convID, err)
		}
		return nil
	})
	return out, err
}

// ErrDMChangesCursor means the cursor is past this conversation's revision.
var ErrDMChangesCursor = errors.New("store: direct message cursor is past the conversation revision")

// ListDMChanges returns up to limit messages of conversation convID whose
// revision is above after, each once as it is now (its send, its latest edit
// or its tombstone), ascending by revision, as viewer reads them;
// ErrDMNotFound when viewer may not see the conversation. It is a read, so it
// asks for visibility and nothing about contact: a block or a switch does not
// refuse it. Removed messages are in it, as tombstones.
func (s *Store) ListDMChanges(ctx context.Context, viewer, convID, after int64, limit int) ([]DMMessage, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: list changes: limit must be positive, got %d", limit)
	}
	if after < 0 {
		return nil, errors.New("store: list changes: a revision is never negative")
	}
	var out []DMMessage
	err := s.dmReadTx(ctx, func(tx execer) error {
		if _, err := dmViewTx(ctx, tx, viewer, convID); err != nil {
			return err
		}
		// Every revision up to the current one was issued in this conversation.
		// An edit or removal may have replaced the row at the requested revision.
		if after > 0 {
			var issued bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM direct_messages WHERE conversation_id = ? AND revision >= ?)`,
				convID, after).Scan(&issued)
			if err != nil {
				return fmt.Errorf("store: check revision cursor in conversation %d: %w", convID, err)
			}
			if !issued {
				return ErrDMChangesCursor
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+dmMessageColumns+dmMessageFrom+
			` WHERE m.conversation_id = ? AND m.revision > ? ORDER BY m.revision ASC LIMIT ?`,
			convID, after, limit)
		if err != nil {
			return fmt.Errorf("store: list changes of conversation %d: %w", convID, err)
		}
		if out, err = scanDMMessagesTx(ctx, tx, rows, viewer); err != nil {
			return fmt.Errorf("store: list changes of conversation %d: %w", convID, err)
		}
		return nil
	})
	return out, err
}

// dmNextRevisionTx is the revision the next change of convID takes: one above
// the largest held. The write lock is held by the caller, so it is not taken
// twice.
func dmNextRevisionTx(ctx context.Context, q execer, convID int64) (int64, error) {
	var rev int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) + 1 FROM direct_messages WHERE conversation_id = ?`, convID).Scan(&rev); err != nil {
		return 0, fmt.Errorf("store: next revision of conversation %d: %w", convID, err)
	}
	return rev, nil
}

// SearchDMMessages returns up to limit messages of conversation convID, as
// viewer reads them, whose body contains every one of words, newest first,
// with id below before (0 starts from the newest); ErrDMNotFound when viewer
// may not see the conversation. The words are plain words, as for
// SearchVisibleMessages: none reaches FTS5's query language. The conversation
// is one token of the match, so the search never leaves it, and a removed
// message matches nothing (its words leave the index when it is removed, and
// the statement leaves it out as well).
func (s *Store) SearchDMMessages(ctx context.Context, viewer, convID int64, words []string, before int64, limit int) ([]DMMessage, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: search direct messages: limit must be positive, got %d", limit)
	}
	if before < 0 {
		return nil, errors.New("store: search direct messages: a cursor is never negative")
	}
	var out []DMMessage
	err := s.dmReadTx(ctx, func(tx execer) error {
		if _, err := dmViewTx(ctx, tx, viewer, convID); err != nil {
			return err
		}
		all := ftsAllWords(words)
		if all == "" {
			return nil
		}
		match := fmt.Sprintf(`fts_conversation : "d%d" AND body : (%s)`, convID, all)
		rows, err := tx.QueryContext(ctx, `SELECT `+dmMessageColumns+`
			FROM direct_messages_fts(?) ix
			JOIN direct_messages m ON m.id = ix.rowid
			LEFT JOIN direct_message_removals r ON r.message_id = m.id
			WHERE m.conversation_id = ? AND r.message_id IS NULL
			  AND (? = 0 OR m.sequence < ?)
			ORDER BY m.sequence DESC LIMIT ?`, match, convID, before, before, limit)
		if err != nil {
			return fmt.Errorf("store: search conversation %d: %w", convID, err)
		}
		if out, err = scanDMMessagesTx(ctx, tx, rows, viewer); err != nil {
			return fmt.Errorf("store: search conversation %d: %w", convID, err)
		}
		return nil
	})
	return out, err
}

// dmNewestMessageIDTx is the id of the newest message of convID, 0 when it
// has none. Removed messages count: their tombstones are in every list. The
// caller has run dmViewTx. Sends allocate the next ID under the write lock
// and MarkDMRead clamps a mark to the newest ID.
func dmNewestMessageIDTx(ctx context.Context, q execer, convID int64) (int64, error) {
	var id int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence), 0) FROM direct_messages WHERE conversation_id = ?`, convID).Scan(&id); err != nil {
		return 0, fmt.Errorf("store: newest message of conversation %d: %w", convID, err)
	}
	return id, nil
}

// DMReadMark is a participant's read mark in one conversation and what is
// unread after it. The zero LastReadID is "never marked", and UpdatedAt is
// then zero too.
type DMReadMark struct {
	ConversationID int64
	LastReadID     int64
	Unread         int
	UpdatedAt      time.Time
}

// dmReadMarkTx reads viewer's mark in convID; the caller has run dmViewTx.
func dmReadMarkTx(ctx context.Context, q execer, convID, viewer int64) (DMReadMark, error) {
	m := DMReadMark{ConversationID: convID}
	var at int64
	err := q.QueryRowContext(ctx, `SELECT last_read_id, updated_at FROM dm_read_marks WHERE principal_id = ? AND conversation_id = ?`,
		viewer, convID).Scan(&m.LastReadID, &at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return DMReadMark{}, fmt.Errorf("store: read mark of conversation %d for principal %d: %w", convID, viewer, err)
	case at > 0:
		// 0 is a mark that never moved (markDMRead records only its read_at).
		m.UpdatedAt = time.UnixMilli(at)
	}
	var uerr error
	m.Unread, uerr = dmUnreadTx(ctx, q, convID, viewer, m.LastReadID)
	return m, uerr
}

// DMReadMarkFor returns viewer's read mark in convID, or ErrDMNotFound.
func (s *Store) DMReadMarkFor(ctx context.Context, viewer, convID int64) (DMReadMark, error) {
	var out DMReadMark
	err := s.dmReadTx(ctx, func(tx execer) error {
		if _, err := dmViewTx(ctx, tx, viewer, convID); err != nil {
			return err
		}
		var err error
		out, err = dmReadMarkTx(ctx, tx, convID, viewer)
		return err
	})
	return out, err
}

// dmNonceReplayTx returns the ID of a matching send, 0 if the nonce is new
// or expired, or ErrDMNonceConflict if it was used with different inputs.
// The caller has run dmViewTx. Revision 1 holds the original body after an
// edit, and attachment rows keep their order even after removal.
func dmNonceReplayTx(ctx context.Context, q execer, post DMPost, since time.Time) (int64, error) {
	var rowID, id int64
	var body string
	err := q.QueryRowContext(ctx, `SELECT m.id, m.sequence, COALESCE(r.body, m.body)
		FROM direct_messages m LEFT JOIN direct_message_revisions r ON r.message_id = m.id AND r.revision = 1
		WHERE m.conversation_id = ? AND m.author_id = ? AND m.client_nonce = ? AND m.created_at >= ?
		ORDER BY m.sequence DESC LIMIT 1`, post.ConversationID, post.AuthorID, post.ClientNonce, since.UnixMilli()).Scan(&rowID, &id, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: look up client nonce in conversation %d: %w", post.ConversationID, err)
	}
	if body != post.Body {
		return 0, ErrDMNonceConflict
	}
	rows, err := q.QueryContext(ctx, `SELECT sequence FROM dm_files WHERE message_id = ? ORDER BY position, id`, rowID)
	if err != nil {
		return 0, fmt.Errorf("store: read original attachments of direct message %d: %w", id, err)
	}
	defer func() { _ = rows.Close() }()
	var files []int64
	for rows.Next() {
		var fid int64
		if err := rows.Scan(&fid); err != nil {
			return 0, fmt.Errorf("store: read original attachments of direct message %d: %w", id, err)
		}
		files = append(files, fid)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: read original attachments of direct message %d: %w", id, err)
	}
	if !slices.Equal(files, post.FileIDs) {
		return 0, ErrDMNonceConflict
	}
	return id, nil
}

type dmEditState struct {
	rowID, author   int64
	removed         bool
	body            string
	created, edited time.Time
	revisions       int
}

// dmEditStateTx returns ErrMessageNotFound when the conversation has no such
// message. The caller has run dmViewTx.
func dmEditStateTx(ctx context.Context, q execer, convID, messageID int64) (dmEditState, error) {
	var state dmEditState
	var c int64
	var e sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT m.id, m.author_id, r.message_id IS NOT NULL, m.body, m.created_at, m.edited_at,
		(SELECT COALESCE(MAX(revision), 0) FROM direct_message_revisions WHERE message_id = m.id)
		FROM direct_messages m LEFT JOIN direct_message_removals r ON r.message_id = m.id
		WHERE m.conversation_id = ? AND m.sequence = ?`, convID, messageID).
		Scan(&state.rowID, &state.author, &state.removed, &state.body, &c, &e, &state.revisions)
	if errors.Is(err, sql.ErrNoRows) {
		return dmEditState{}, ErrMessageNotFound
	}
	if err != nil {
		return dmEditState{}, fmt.Errorf("store: read message %d: %w", messageID, err)
	}
	state.created = time.UnixMilli(c)
	if e.Valid {
		state.edited = time.UnixMilli(e.Int64)
	}
	return state, nil
}

// dmMessageAuthorTx returns the row ID, author and removal state of messageID
// in convID, or ErrMessageNotFound. The caller has run dmViewTx.
func dmMessageAuthorTx(ctx context.Context, q execer, convID, messageID int64) (rowID, author int64, removed bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT m.id, m.author_id, r.message_id IS NOT NULL
		FROM direct_messages m LEFT JOIN direct_message_removals r ON r.message_id = m.id
		WHERE m.conversation_id = ? AND m.sequence = ?`, convID, messageID).Scan(&rowID, &author, &removed)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, ErrMessageNotFound
	}
	if err != nil {
		return 0, 0, false, fmt.Errorf("store: read message %d: %w", messageID, err)
	}
	return rowID, author, removed, nil
}

// ErrDMFileNotAttachable is a send naming a file that is not the author's to
// attach: unknown, another conversation's, another participant's, already
// attached, or named twice. One error for each, so a send never says which.
var ErrDMFileNotAttachable = errors.New("store: direct message file not attachable")

// dmAttachableTx returns the private row id of file fileID (its sequence
// number in convID) if it is unattached, in convID and uploaded by author, or
// 0 if not. The caller has run dmViewTx.
func dmAttachableTx(ctx context.Context, q execer, convID, author, fileID int64) (int64, error) {
	var rowID int64
	err := q.QueryRowContext(ctx, `SELECT id FROM dm_files
		WHERE conversation_id = ? AND sequence = ? AND uploader_id = ? AND message_id IS NULL`,
		convID, fileID, author).Scan(&rowID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: read file %d: %w", fileID, err)
	}
	return rowID, nil
}

// dmNextFileIDTx takes the next file id of convID. The conversation keeps the
// largest it gave (dm_conversations.newest_file), so an id is never given
// again, not even that of an upload that expired: a message that waits to be
// sent may still name it. An upload that is rolled back gives its id back.
func dmNextFileIDTx(ctx context.Context, tx execer, convID int64) (int64, error) {
	var id int64
	if err := tx.QueryRowContext(ctx, `UPDATE dm_conversations SET newest_file = newest_file + 1 WHERE id = ? RETURNING newest_file`, convID).Scan(&id); err != nil {
		return 0, fmt.Errorf("store: number file in conversation %d: %w", convID, err)
	}
	return id, nil
}

// DMFile is the metadata of a file of a conversation. The bytes are the blob
// store's, by SHA256.
type DMFile struct {
	// ID is the file's sequence number within ConversationID, as a message's
	// is: ids of different conversations are unrelated, and the row key under
	// them is never shown.
	ID             int64
	ConversationID int64
	UploaderID     int64
	Filename       string
	MediaType      string
	Size           int64
	SHA256         string
	CreatedAt      time.Time
}

// dmFileTx reads file fileID of conversation convID for viewer, who must be a
// participant who may see the conversation (dmViewTx, first: a conversation
// the viewer cannot see answers the same whatever the file id). The file is
// readable when it is attached to a message that stands, or unattached and
// viewer uploaded it: a removed message's files go with it, and one
// participant's upload waiting for a send is not the other's to see. Every
// other case is ErrDMNotFound. The id is only meaningful within convID, so a
// file of another conversation (or any channel file) cannot be named here.
func dmFileTx(ctx context.Context, q execer, viewer, convID, fileID int64) (DMFile, error) {
	if _, err := dmViewTx(ctx, q, viewer, convID); err != nil {
		return DMFile{}, err
	}
	var f DMFile
	var at int64
	err := q.QueryRowContext(ctx, `SELECT fl.sequence, fl.conversation_id, fl.uploader_id, fl.filename, fl.media_type, fl.size, fl.sha256, fl.created_at
		FROM dm_files fl
		WHERE fl.conversation_id = ?2 AND fl.sequence = ?3 AND (
			(fl.message_id IS NULL AND fl.uploader_id = ?1)
			OR (fl.message_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM direct_message_removals r WHERE r.message_id = fl.message_id)))`,
		viewer, convID, fileID).Scan(&f.ID, &f.ConversationID, &f.UploaderID, &f.Filename, &f.MediaType, &f.Size, &f.SHA256, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return DMFile{}, ErrDMNotFound
	}
	if err != nil {
		return DMFile{}, fmt.Errorf("store: read file %d: %w", fileID, err)
	}
	f.CreatedAt = time.UnixMilli(at)
	return f, nil
}

// DMFileVisibleTo returns the metadata of file fileID of conversation convID
// if viewer may read it: the one rule for DM files, the conversation's
// visibility and the file's own (dmFileTx). Anything else is ErrDMNotFound,
// whether or not the file exists. Reading stays open when the DM switches are
// off or the pair is blocked (design §3.2: reads are allowed). Agents never
// read DM files: that is the caller's rule (requireDMCredential), and a viewer
// here is a human who stands.
func (s *Store) DMFileVisibleTo(ctx context.Context, viewer, convID, fileID int64) (DMFile, error) {
	var out DMFile
	err := s.dmReadTx(ctx, func(tx execer) (err error) {
		out, err = dmFileTx(ctx, tx, viewer, convID, fileID)
		return err
	})
	return out, err
}

// The functions below are the system and owner-only reads of dm_files that
// the upload quotas and expiry need (#2292, #2323). None returns a file to
// anyone: they count an uploader's own rows, delete pending rows no message
// carries, and say whether a blob is still named. They live here because this
// is the only file that reads DM rows.

// dmPendingUploadsTx is how many DM files uploader holds that no message
// carries, and their bytes.
func dmPendingUploadsTx(ctx context.Context, q execer, uploader int64) (count, bytes int64, err error) {
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size), 0) FROM dm_files WHERE uploader_id = ? AND message_id IS NULL`,
		uploader).Scan(&count, &bytes); err != nil {
		return 0, 0, fmt.Errorf("store: count pending DM uploads of principal %d: %w", uploader, err)
	}
	return count, bytes, nil
}

// dmTotalUploadBytesTx is how many bytes uploader holds in DM files, attached
// and pending.
func dmTotalUploadBytesTx(ctx context.Context, q execer, uploader int64) (bytes int64, err error) {
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0) FROM dm_files WHERE uploader_id = ?`, uploader).Scan(&bytes); err != nil {
		return 0, fmt.Errorf("store: count DM upload bytes of principal %d: %w", uploader, err)
	}
	return bytes, nil
}

// dmSumUploadBytes adds DM bytes, attached and pending, to the operator's
// per-account totals.
func dmSumUploadBytes(ctx context.Context, q execer, ids string, totals map[int64]int64) error {
	return sumUploadBytes(ctx, q, `SELECT uploader_id, SUM(size) FROM dm_files
		WHERE uploader_id IN (SELECT value FROM json_each(?)) GROUP BY uploader_id`, ids, totals)
}

// dmExpirePendingTx deletes the DM files created before cutoffMs that no
// message carries, audits each one at now, and returns the hashes of their
// bytes and how many went.
func dmExpirePendingTx(ctx context.Context, q execer, cutoffMs int64, now time.Time) (hashes []string, rows int64, err error) {
	type expiredFile struct {
		conversation, id, size int64
		sha256                 string
	}
	var expired []expiredFile
	found, err := q.QueryContext(ctx, `SELECT conversation_id, sequence, size, sha256 FROM dm_files WHERE message_id IS NULL AND created_at < ? ORDER BY id`, cutoffMs)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list expired DM uploads: %w", err)
	}
	for found.Next() {
		var f expiredFile
		if err := found.Scan(&f.conversation, &f.id, &f.size, &f.sha256); err != nil {
			_ = found.Close()
			return nil, 0, fmt.Errorf("store: list expired DM uploads: %w", err)
		}
		expired = append(expired, f)
	}
	if err := found.Close(); err != nil {
		return nil, 0, fmt.Errorf("store: list expired DM uploads: %w", err)
	}
	res, err := q.ExecContext(ctx, `DELETE FROM dm_files WHERE message_id IS NULL AND created_at < ?`, cutoffMs)
	if err != nil {
		return nil, 0, fmt.Errorf("store: delete expired DM uploads: %w", err)
	}
	if rows, err = res.RowsAffected(); err != nil {
		return nil, 0, fmt.Errorf("store: delete expired DM uploads: %w", err)
	}
	seen := make(map[string]bool, len(expired))
	for _, f := range expired {
		if !seen[f.sha256] {
			hashes = append(hashes, f.sha256)
			seen[f.sha256] = true
		}
		if err := appendAuditEventTx(ctx, q, hostActor, AuditFileExpired, fmt.Sprintf("dm_file:%d:%d", f.conversation, f.id),
			fmt.Sprintf("conversation=%d size=%d sha256=%s", f.conversation, f.size, f.sha256), now); err != nil {
			return nil, 0, err
		}
	}
	return hashes, rows, nil
}

// dmBlobReferencedTx reports whether any DM file row names the bytes with
// this hash.
func dmBlobReferencedTx(ctx context.Context, q execer, sum string) (bool, error) {
	var used bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dm_files WHERE sha256 = ?)`, sum).Scan(&used); err != nil {
		return false, fmt.Errorf("store: check DM blob references: %w", err)
	}
	return used, nil
}

// dmSelfMadeCond is the stored provenance and scope required by DM reads.
// Both deferred delivery paths also check expiry and revocation at read time.
const dmSelfMadeCond = `c.self_made = 1 AND c.setup_totp_only = 0`

// pendingDMCandidates selects unread messages with the same conversation
// predicate as /changes. No block or DM contact setting changes this result.
func pendingDMCandidates(ctx context.Context, q execer, viewer int64, after PendingNotificationPosition, limit int) ([]pendingDirect, error) {
	rows, err := q.QueryContext(ctx, `SELECT m.conversation_id, m.sequence, m.author_id, m.created_at, m.body,
		EXISTS (SELECT 1 FROM dm_files attachment WHERE attachment.message_id = m.id AND substr(attachment.filename, 1, ?2) = ?3)
		FROM dm_conversations c JOIN direct_messages m ON m.conversation_id = c.id
		LEFT JOIN dm_read_marks rm ON rm.conversation_id = c.id AND rm.principal_id = ?1
		WHERE `+dmVisibleCond+`
		AND m.sequence > COALESCE(rm.last_read_id, 0) AND m.author_id <> ?1
		AND NOT EXISTS (SELECT 1 FROM direct_message_removals r WHERE r.message_id = m.id)
		AND (m.created_at, m.conversation_id, m.sequence) > (?4, ?5, ?6)
		ORDER BY m.created_at, m.conversation_id, m.sequence LIMIT ?7`,
		viewer, len(schema.SpoilerFilePrefix), schema.SpoilerFilePrefix, after.At, after.ConversationID, after.MessageID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []pendingDirect
	for rows.Next() {
		c := pendingDirect{}
		if err := rows.Scan(&c.position.ConversationID, &c.position.MessageID, &c.author, &c.position.At, &c.body, &c.spoiler); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DMPushTargets uses the same read rule as the feed, for the recipient's own
// active registrations. The sender calls it again immediately before every
// attempt, including retries. Only registration data leaves the store.
func (s *Store) DMPushTargets(ctx context.Context, conversation, message int64, now time.Time) ([]PushWakeTarget, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.credential_id, r.principal_id, r.endpoint, r.p256dh, r.auth,
		r.last_wake_at, r.last_fetch_at
		FROM dm_conversations d
		JOIN direct_messages m ON m.conversation_id = d.id AND m.sequence = ?
		JOIN push_registrations r ON r.principal_id = CASE WHEN d.lo = m.author_id THEN d.hi ELSE d.lo END
		JOIN credentials c ON c.id = r.credential_id AND c.principal_id = r.principal_id
		JOIN principals p ON p.id = c.principal_id
		JOIN notification_preferences np ON np.credential_id = c.id
		WHERE d.id = ? AND r.state = 'active' AND r.transport = 'webpush'
		AND `+liveCredentialWhere(now)+` AND `+dmSelfMadeCond+`
		AND np.policy IN ('mentions', 'all') AND `+dmVisibleSQL("d", "p.id")+`
		AND NOT EXISTS (SELECT 1 FROM direct_message_removals removed WHERE removed.message_id = m.id)
		ORDER BY r.id LIMIT ?`, message, conversation, pushTargetScanBound) // #nosec G202 -- only constant predicates and the server clock
	if err != nil {
		return nil, fmt.Errorf("store: DM push targets: %w", err)
	}
	return scanPushWakeTargets(rows, "DM push targets")
}

// scanPushWakeTargets reads the registration columns of a push targets query
// and closes rows.
func scanPushWakeTargets(rows *sql.Rows, what string) ([]PushWakeTarget, error) {
	defer func() { _ = rows.Close() }()
	var targets []PushWakeTarget
	for rows.Next() {
		var target PushWakeTarget
		var wake, fetch sql.NullInt64
		if err := rows.Scan(&target.RegistrationID, &target.CredentialID, &target.PrincipalID,
			&target.Endpoint, &target.P256DH, &target.Auth, &wake, &fetch); err != nil {
			return nil, fmt.Errorf("store: %s: %w", what, err)
		}
		if wake.Valid {
			target.LastWakeAt = time.UnixMilli(wake.Int64)
		}
		if fetch.Valid {
			target.LastFetchAt = time.UnixMilli(fetch.Int64)
		}
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

// Missed calls in the v2 feed (issue #2240; design §4.1, "a missed-call
// record for the callee alone").
//
// The attempt row is the record: an attempt reaches the state missed once,
// by a compare-and-swap on its revision, so it is one entry, named by its id
// and that revision. Declined, cancelled, answered, unavailable and revoked
// attempts never reach that state and are never candidates.
//
// missedCallPendingSQL is what makes the missed call `call` pending for
// `viewer` when the earliest pending ended_at is `since`: viewer is its
// callee (never its caller, as in the call history, private_call_read.go),
// it was missed within schema.MissedCallPendingSeconds, and viewer has not
// marked the conversation read since (read_at, which every mark moves, even
// one in an empty or fully read conversation). Each reader adds the
// conversation's visibility (dmVisibleSQL) and the call history's pair check
// (privateCallPairTx) itself.
func missedCallPendingSQL(call, viewer, since string) string {
	return fmt.Sprintf(`%[1]s.callee = %[2]s AND %[1]s.state = 'missed' AND %[1]s.ended_at IS NOT NULL AND %[1]s.ended_at >= %[3]s
	AND NOT EXISTS (SELECT 1 FROM dm_read_marks rm
		WHERE rm.principal_id = %[2]s AND rm.conversation_id = %[1]s.conversation_id AND rm.read_at >= %[1]s.ended_at)`, call, viewer, since)
}

// missedCallPendingSince is the earliest ended_at of a missed call that is
// still pending at now.
func missedCallPendingSince(now time.Time) int64 {
	return now.Add(-schema.MissedCallPendingSeconds * time.Second).UnixMilli()
}

// pendingMissedCallCandidates selects the reader's pending missed calls past
// after, in the feed's order (PendingNotificationPosition.Less), with the
// same conversation predicate as the feed's DMs. A message position's CallID
// is empty, so every call at its (At, ConversationID) is past it: calls sort
// after the DMs there.
//
// The call history's pair check (privateCallPairTx: the conversation
// visible, dmVisibleCond, and the caller someone the callee may know,
// dmMayKnowTx's rule) is in the statement, so an attempt the history refuses
// is never a candidate: it never moves the feed's cursor or counts toward
// its bounds.
func pendingMissedCallCandidates(ctx context.Context, q execer, viewer int64, after PendingNotificationPosition, now time.Time, limit int) ([]pendingMissedCall, error) {
	seeAll, err := permittedTx(ctx, q, viewer, schema.PermSeeMemberDirectory)
	if err != nil {
		return nil, err
	}
	// The may-know fragment's placeholders are bare and come first, in the
	// CTE, so SQLite numbers them ?1 to ?3; every one of them is the viewer,
	// as ?1 is in the rest. Without see_member_directory there are three;
	// with it none, and ?2 and ?3 are bound and unused.
	known, knownArgs, _ := knownPrincipalsSQL(viewer, seeAll)
	if len(knownArgs) > 3 {
		return nil, fmt.Errorf("store: pending missed calls: the may-know fragment has %d arguments, at most 3 are bound", len(knownArgs))
	}
	for _, a := range knownArgs {
		if id, ok := a.(int64); !ok || id != viewer {
			return nil, fmt.Errorf("store: pending missed calls: a may-know argument is %v, not the viewer", a)
		}
	}
	args := []any{viewer, viewer, viewer}
	// has_message is the conversation's Revision > 0 that dmFillPeerTx reads:
	// a conversation with no message names its peer only to who may know them.
	rows, err := q.QueryContext(ctx, `WITH known_caller(id) AS (
			SELECT p.id FROM principals p WHERE `+dmLivePrincipalCond+` AND (`+known+`))
		SELECT pc.id, pc.revision, pc.conversation_id, pc.caller, pc.ended_at,
		EXISTS (SELECT 1 FROM direct_messages hm WHERE hm.conversation_id = pc.conversation_id)
		FROM private_calls pc JOIN dm_conversations c ON c.id = pc.conversation_id
		WHERE `+missedCallPendingSQL("pc", "?1", "?4")+` AND `+dmVisibleCond+`
		AND pc.caller IN (SELECT id FROM known_caller)
		AND (pc.ended_at, pc.conversation_id, pc.id) > (?5, ?6, ?7)
		ORDER BY pc.ended_at, pc.conversation_id, pc.id LIMIT ?8`, // #nosec G202 -- only constant predicates
		append(args, missedCallPendingSince(now), after.At, after.ConversationID, after.CallID, limit)...)
	if err != nil {
		return nil, fmt.Errorf("store: pending missed calls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []pendingMissedCall
	for rows.Next() {
		var c pendingMissedCall
		var id string
		var conversation, ended int64
		if err := rows.Scan(&id, &c.revision, &conversation, &c.caller, &ended, &c.hasMessage); err != nil {
			return nil, fmt.Errorf("store: pending missed calls: %w", err)
		}
		c.position = missedCallPosition(ended, conversation, id)
		out = append(out, c)
	}
	return out, rows.Err()
}

// missedCallPairTx is the call history's pair check (privateCallPairTx) for
// the callee: false where the history would refuse the pair.
func missedCallPairTx(ctx context.Context, q execer, callee, conversation int64) (bool, error) {
	_, err := privateCallPairTx(ctx, q, callee, conversation)
	if errors.Is(err, ErrPrivateCallPair) {
		return false, nil
	}
	return err == nil, err
}

// MissedCallPushTargets returns the registrations that the one wake of a
// missed call goes to: the callee's own, under the feed's rule for the entry
// (missedCallPendingSQL and the conversation's visibility, so a wake never
// announces an entry the feed would not give) and DMPushTargets' rule for the
// credential (a live, self-made sign-in whose policy is mentions or all).
// The attempt must still be missed at revision: a stale post wakes nobody.
// The sender calls it again before every attempt. Only registration data
// leaves the store.
func (s *Store) MissedCallPushTargets(ctx context.Context, callID string, revision int64, now time.Time) ([]PushWakeTarget, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// The call history's pair check, as the feed applies it: where the
	// history refuses the pair, there is no entry and no wake.
	var callee, conversation int64
	switch err := tx.QueryRowContext(ctx, `SELECT callee, conversation_id FROM private_calls WHERE id = ? AND revision = ?`,
		callID, revision).Scan(&callee, &conversation); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("store: missed call push targets: %w", err)
	}
	if ok, err := missedCallPairTx(ctx, tx, callee, conversation); err != nil || !ok {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.id, r.credential_id, r.principal_id, r.endpoint, r.p256dh, r.auth,
		r.last_wake_at, r.last_fetch_at
		FROM private_calls pc
		JOIN dm_conversations d ON d.id = pc.conversation_id
		JOIN push_registrations r ON r.principal_id = pc.callee
		JOIN credentials c ON c.id = r.credential_id AND c.principal_id = r.principal_id
		JOIN principals p ON p.id = c.principal_id
		JOIN notification_preferences np ON np.credential_id = c.id
		WHERE pc.id = ?1 AND pc.revision = ?2 AND `+missedCallPendingSQL("pc", "p.id", "?3")+`
		AND r.state = 'active' AND r.transport = 'webpush'
		AND `+liveCredentialWhere(now)+` AND `+dmSelfMadeCond+`
		AND np.policy IN ('mentions', 'all') AND `+dmVisibleSQL("d", "p.id")+`
		ORDER BY r.id LIMIT ?4`, // #nosec G202 -- only constant predicates and the server clock
		callID, revision, missedCallPendingSince(now), pushTargetScanBound)
	if err != nil {
		return nil, fmt.Errorf("store: missed call push targets: %w", err)
	}
	return scanPushWakeTargets(rows, "missed call push targets")
}

// Ring wakes (issue #2867; ADR-016's amendment "Direct messages and 1:1 calls
// in the Android app", item 4). A ringing attempt sends the callee one
// content-free wake, and its end sends one more, so that a phone in the
// background can ring and then withdraw the ring. A timeout sends neither the
// end wake nor anything here: its missed-call wake (MissedCallPushTargets) is
// also its end of ringing.
//
// An attempt is created ringing at revision 1 (or unavailable, which is
// terminal and queues nothing), and every transition raises the revision by
// exactly 1, so revision 1 is the ring and revision 2 is the one way out of
// ringing (schema.PrivateCallTransitions: ringing is entered only from none).

// RingCallRevision is the revision at which an attempt rings, and
// RingEndCallRevision the one at which it leaves ringing.
const (
	RingCallRevision    int64 = 1
	RingEndCallRevision int64 = 2
)

// RingingCallPushTargets returns the registrations that a ring wake
// (revision RingCallRevision) or an end-of-ringing wake (RingEndCallRevision)
// of the attempt goes to: the callee's own, never the caller's, under
// DMPushTargets' rule for the credential (a live, self-made sign-in whose
// policy is mentions or all, so no act-as registration and none under off),
// with the conversation visible to the callee. The pair must still be one the
// callee could be called by now: the caller may contact the callee
// (dmContactTx: standing, the DM switches, a block either way, the callee's
// contact preference, and each may know the other), the pair is reachable
// (dmPairReachableTx), the call history admits it (privateCallPairTx), and
// the callee is a human who may use voice. A callee whose eligibility changes
// mid-ring therefore gets no further wake, and where the end came from a block
// or a revocation the rule may leave nobody, which the ring deadline covers.
//
// A ring wake needs the attempt still ringing at revision 1, before its
// deadline: a stale ring wakes nobody. An end-of-ringing wake needs the
// attempt past ringing and not missed. It admits a later revision too: an
// answer is followed within seconds by the join (revision 3), and the phone
// that still rings needs its ring withdrawn all the same. Any other revision
// wakes nobody. The sender calls it again before every attempt. Only
// registration data leaves the store.
func (s *Store) RingingCallPushTargets(ctx context.Context, callID string, revision int64, now time.Time) ([]PushWakeTarget, error) {
	if revision != RingCallRevision && revision != RingEndCallRevision {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var caller, callee, conversation, stored int64
	var state schema.PrivateCallState
	var deadline sql.NullInt64
	switch err := tx.QueryRowContext(ctx, `SELECT caller, callee, conversation_id, revision, state, deadline FROM private_calls WHERE id = ?`,
		callID).Scan(&caller, &callee, &conversation, &stored, &state, &deadline); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("store: ringing call push targets: %w", err)
	}
	if !ringWakeDue(revision, stored, state, deadline, now) {
		return nil, nil
	}
	// Every question is asked before the answers are combined, as an invite
	// asks them (calleeAvailable), and each failure is the same nobody.
	contactErr := dmContactTx(ctx, tx, caller, callee, dmActCall)
	if contactErr != nil && !errors.Is(contactErr, ErrDMContactUnavailable) {
		return nil, contactErr
	}
	reachable, err := dmPairReachableTx(ctx, tx, caller, callee)
	if err != nil {
		return nil, err
	}
	pair, err := missedCallPairTx(ctx, tx, callee, conversation)
	if err != nil {
		return nil, err
	}
	voice, err := privateCallVoiceAllowed(ctx, tx, callee)
	if err != nil {
		return nil, err
	}
	if contactErr != nil || !reachable || !pair || !voice {
		return nil, nil
	}
	// The statement names the revision just read, in the same read
	// transaction, so the rows are the callee's for that one revision.
	rows, err := tx.QueryContext(ctx, `SELECT r.id, r.credential_id, r.principal_id, r.endpoint, r.p256dh, r.auth,
		r.last_wake_at, r.last_fetch_at
		FROM private_calls pc
		JOIN dm_conversations d ON d.id = pc.conversation_id
		JOIN push_registrations r ON r.principal_id = pc.callee
		JOIN credentials c ON c.id = r.credential_id AND c.principal_id = r.principal_id
		JOIN principals p ON p.id = c.principal_id
		JOIN notification_preferences np ON np.credential_id = c.id
		WHERE pc.id = ?1 AND pc.revision = ?2 AND p.id <> pc.caller AND p.kind = 'human'
		AND r.state = 'active' AND r.transport = 'webpush'
		AND `+liveCredentialWhere(now)+` AND `+dmSelfMadeCond+`
		AND np.policy IN ('mentions', 'all') AND `+dmVisibleSQL("d", "p.id")+`
		ORDER BY r.id LIMIT ?3`, // #nosec G202 -- only constant predicates and the server clock
		callID, stored, pushTargetScanBound)
	if err != nil {
		return nil, fmt.Errorf("store: ringing call push targets: %w", err)
	}
	return scanPushWakeTargets(rows, "ringing call push targets")
}

// ringWakeDue reports whether a ring wake (revision RingCallRevision) or an
// end-of-ringing wake (RingEndCallRevision) still says something true of the
// attempt as stored: still ringing before its deadline, or past ringing by a
// way other than a timeout (whose missed-call wake stands for its end).
func ringWakeDue(revision, stored int64, state schema.PrivateCallState, deadline sql.NullInt64, now time.Time) bool {
	switch revision {
	case RingCallRevision:
		return stored == RingCallRevision && state == schema.PrivateCallStateRinging &&
			deadline.Valid && now.UnixMilli() < deadline.Int64
	case RingEndCallRevision:
		return stored >= RingEndCallRevision && state != schema.PrivateCallStateRinging &&
			state != schema.PrivateCallStateMissed && state != schema.PrivateCallStateUnavailable
	}
	return false
}
