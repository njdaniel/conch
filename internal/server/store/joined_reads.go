package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Joined reads (issue #3801). A post wakes every events socket of its
// channel at the same moment, and each of them asks the same question for its
// own reader: is this one still a member, may this one see the message, what
// is this one's unread count. Asked one by one, 200 readers are over a
// thousand statements for one post. Asked together they are a few.
//
// The rule, which is what makes joining safe: AN ANSWER COMES FROM A READ
// THAT BEGAN AFTER THE QUESTION WAS ASKED. Nothing is kept: an answer goes to
// those who were waiting when its read began, and to no one who asks later,
// not even while that read is still running. So a caller learns nothing older
// than it would have learned by reading for itself at the moment it asked,
// and a removal, a ban, a hidden or disabled principal that committed before
// the question is in the answer. There is no cache and so nothing to
// invalidate, also for a change another process wrote to the file.
//
// The second rule: a joined statement answers for each reader by the same SQL
// condition as the single read (messageVisible, liveMembers), with the
// reader's id taken from the list of askers. Each caller is given the answer
// for the reader it passed, never another's.

// joinedReadTimeout bounds one joined read. A read of several statements gives
// each statement this limit instead. The read serves callers whose own
// contexts may end while others still wait, so it runs under none of them.
const joinedReadTimeout = 5 * time.Second

// errJoinedRead is what callers get if a joined read ended without an answer.
var errJoinedRead = errors.New("store: a joined read ended without an answer")

// joinedReads joins the questions of one kind. K names what is asked about
// (a channel, a message): only questions with the same key are joined. A is
// what one caller asks (its reader) and V the answer to all of them.
type joinedReads[K comparable, A, V any] struct {
	mu sync.Mutex
	// running holds the keys a read is running for, with the questions that
	// came meanwhile: they wait for the next read, or nil when none did.
	running map[K]*joinedRead[A, V]
	// timeout bounds one read, or one statement of a batched read; zero is
	// joinedReadTimeout. Only tests set it.
	timeout time.Duration
}

func (j *joinedReads[K, A, V]) readTimeout() time.Duration {
	if j.timeout == 0 {
		return joinedReadTimeout
	}
	return j.timeout
}

// joinedRead is one read and the questions it answers.
type joinedRead[A, V any] struct {
	asked []A
	start chan struct{} // closed when the read before it has ended
	done  chan struct{} // closed when v and err are set
	v     V
	err   error
}

func newJoinedRead[A, V any]() *joinedRead[A, V] {
	return &joinedRead[A, V]{start: make(chan struct{}), done: make(chan struct{}), err: errJoinedRead}
}

// do answers ask with read, which is given the question of every caller it
// answers. The first caller for a key reads at once. Those who come while it
// reads are answered together by one read after it, made by the first of
// them. The value is shared: a caller must not change it. at is the place of
// the caller's own question among those that were asked.
func (j *joinedReads[K, A, V]) do(ctx context.Context, key K, ask A, read func(ctx context.Context, asked []A) (V, error)) (V, int, error) {
	return j.doRead(ctx, key, ask, read, true)
}

// doBatched is do for a read of several statements. read gives each statement
// its own time limit instead of do bounding the whole read.
func (j *joinedReads[K, A, V]) doBatched(ctx context.Context, key K, ask A, read func(ctx context.Context, asked []A) (V, error)) (V, int, error) {
	return j.doRead(ctx, key, ask, read, false)
}

func (j *joinedReads[K, A, V]) doRead(ctx context.Context, key K, ask A, read func(ctx context.Context, asked []A) (V, error), wholeReadTimeout bool) (v V, at int, err error) {
	j.mu.Lock()
	if j.running == nil {
		j.running = map[K]*joinedRead[A, V]{}
	}
	next, busy := j.running[key]
	if busy && next != nil {
		at = len(next.asked)
		next.asked = append(next.asked, ask)
		j.mu.Unlock()
		select {
		case <-next.done:
			return next.v, at, next.err
		case <-ctx.Done():
			return v, 0, ctx.Err()
		}
	}
	mine := newJoinedRead[A, V]()
	mine.asked = []A{ask}
	if busy {
		// The first to come while a read runs makes the next one, for
		// everybody who joins until then. It waits even if ctx ends, since
		// the others count on it; the read before it is bounded.
		j.running[key] = mine
		j.mu.Unlock()
		<-mine.start
	} else {
		j.running[key] = nil
		j.mu.Unlock()
	}
	// Nobody joins mine any more: its predecessor took it off the map before
	// it closed start, or it never was there.
	defer func() {
		j.mu.Lock()
		if after := j.running[key]; after != nil {
			j.running[key] = nil
			close(after.start)
		} else {
			delete(j.running, key)
		}
		j.mu.Unlock()
		close(mine.done)
	}()
	rctx := context.WithoutCancel(ctx)
	if wholeReadTimeout {
		var cancel context.CancelFunc
		rctx, cancel = context.WithTimeout(rctx, j.readTimeout())
		defer cancel()
	}
	mine.v, mine.err = read(rctx, mine.asked)
	return mine.v, 0, mine.err
}

// listKey names a joined list: a channel, and how far back it reaches where
// that is part of the question.
type listKey struct {
	channelID int64
	within    time.Duration
}

// JoinedIsChannelMember is IsChannelMember, joined.
func (s *Store) JoinedIsChannelMember(ctx context.Context, channelID, principalID int64) (bool, error) {
	members, _, err := s.joinedMembers.do(ctx, channelID, principalID, func(ctx context.Context, asked []int64) (map[int64]bool, error) {
		return s.membersAmong(ctx, channelID, asked)
	})
	return members[principalID], err
}

// membersAmong says which of principalIDs are live members of channelID: the
// condition of IsChannelMember.
func (s *Store) membersAmong(ctx context.Context, channelID int64, principalIDs []int64) (map[int64]bool, error) {
	list, err := json.Marshal(principalIDs)
	if err != nil {
		return nil, fmt.Errorf("store: check members of channel %d: %w", channelID, err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT principal_id FROM "+liveMembers+" WHERE channel_id = ? AND principal_id IN (SELECT value FROM json_each(?))",
		channelID, string(list))
	if err != nil {
		return nil, fmt.Errorf("store: check members of channel %d: %w", channelID, err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]bool, len(principalIDs))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: check members of channel %d: %w", channelID, err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: check members of channel %d: %w", channelID, err)
	}
	return out, nil
}

// JoinedListChannelSessions is ListChannelSessions, joined. The list is the
// same for every reader; what of it a reader is shown is the caller's to
// decide, as it is for ListChannelSessions. It is shared: do not change it.
func (s *Store) JoinedListChannelSessions(ctx context.Context, channelID int64, now time.Time, within time.Duration) ([]Session, error) {
	list, _, err := s.joinedSessions.do(ctx, listKey{channelID, within}, struct{}{}, func(ctx context.Context, _ []struct{}) ([]Session, error) {
		return s.ListChannelSessions(ctx, channelID, now, within)
	})
	return list, err
}

// JoinedListChannelMembers is ListChannelMembers, joined; as for the
// sessions, the list is every reader's and shared.
func (s *Store) JoinedListChannelMembers(ctx context.Context, channelID int64) ([]ChannelMember, error) {
	list, _, err := s.joinedMemberLists.do(ctx, channelID, struct{}{}, func(ctx context.Context, _ []struct{}) ([]ChannelMember, error) {
		return s.ListChannelMembers(ctx, channelID)
	})
	return list, err
}
