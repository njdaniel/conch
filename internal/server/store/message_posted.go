package store

import "context"

// OnMessagePosted installs the callback for every channel message this store
// stores: posts, replies, whispers, a bot's reply. Set it before using the
// store concurrently.
//
// fn is called once the message is committed and while the writer still has
// its turn to write. Ids are given out in the same turn, so the calls come one
// at a time and in the order of the ids, which nothing that starts after the
// write has returned can know (issue #3831). Every other writer waits for
// fn: it may take a note of the message and must do nothing that can block or
// that writes. The function it returns runs on the same goroutine after the
// turn has ended, and before the store's method returns; there the message
// can be delivered. A refused or failed post calls neither.
//
// recipients are the readers of a scoped message, and nil for a channel-wide
// one. Both arguments are shared with the poster: do not change them.
func (s *Store) OnMessagePosted(fn func(msg Message, recipients []int64) (deliver func())) {
	s.messagePosted = fn
}

// withMessageTx is withImmediateTx for a transaction that stores one channel
// message: every caller of insertChannelWideTx and insertScopedTx goes through
// it (TestStoredMessagesAreAnnounced). fn leaves the stored message in msg and
// its recipients in recipients, which may be nil; they are read after the
// commit, for OnMessagePosted.
func (s *Store) withMessageTx(ctx context.Context, msg *Message, recipients *[]int64, fn func(tx execer) error) error {
	deliver, err := s.messageInTurn(ctx, msg, recipients, fn)
	if err != nil {
		return err
	}
	if deliver != nil {
		deliver()
	}
	return nil
}

// messageInTurn is the part of withMessageTx that has the turn to write.
func (s *Store) messageInTurn(ctx context.Context, msg *Message, recipients *[]int64, fn func(tx execer) error) (deliver func(), err error) {
	done, err := s.takeWriteTurn(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if err := s.immediateTxInTurn(ctx, fn); err != nil {
		return nil, err
	}
	if s.messagePosted == nil {
		return nil, nil
	}
	var to []int64
	if recipients != nil {
		to = *recipients
	}
	return s.messagePosted(*msg, to), nil
}
