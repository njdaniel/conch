package server

import (
	"context"
	"sync"

	"github.com/njdaniel/conch/internal/server/store"
)

// Delivery of new messages (issue #3831). A message is stored first and sent
// to the sockets afterwards, so a crash in between loses a delivery, never
// data. Each post has its own handler, and a handler that sent its own message
// could be overtaken by the one of the next post: every socket then got the
// higher id first, and a client whose connection ended between the two resumed
// after the higher one and never got the lower.
//
// So no handler sends its message itself. The store tells of every stored
// message in the order of the ids (store.OnMessagePosted), postQueue keeps
// that order, and deliverPosted sends from its head. This is the one place
// that sends a new message, whichever way it was posted: REST, MCP, a webhook
// or a server bot.

// postedMessage is a stored message that waits to be sent. recipients are the
// readers of a scoped one.
type postedMessage struct {
	msg        store.Message
	recipients []int64
}

// postQueue holds the messages that are stored and not sent yet, in the order
// of their ids. It is as long as the number of posts between their commit and
// the end of their delivery, so it is usually empty.
type postQueue struct {
	// sending is held by the handler that sends. Its holder does not wait for
	// a reader, the network or the store; a handler waiting for it has ended
	// its write, so no writer waits for it either.
	sending sync.Mutex

	// mu guards the fields below, never for longer than a few assignments:
	// add runs while the store's next writer waits. Nothing else is locked
	// while it is held.
	mu      sync.Mutex
	waiting []postedMessage
	newest  int64
}

// add appends a stored message. The caller has the store's turn to write.
func (q *postQueue) add(m postedMessage) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiting = append(q.waiting, m)
	q.newest = m.msg.ID
}

// take removes the message at the head if its id is not above id.
func (q *postQueue) take(id int64) (m postedMessage, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 || q.waiting[0].msg.ID > id {
		return postedMessage{}, false
	}
	m = q.waiting[0]
	q.waiting[0] = postedMessage{} // or the array keeps the message alive
	if q.waiting = q.waiting[1:]; len(q.waiting) == 0 {
		q.waiting = nil
	}
	return m, true
}

// newestStored is the highest id added since the server started, 0 if none.
func (q *postQueue) newestStored() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.newest
}

// messagePosted is the store's callback for a stored message: it takes the
// message's place in the order and leaves the sending for after the turn.
func (s *Server) messagePosted(msg store.Message, recipients []int64) (deliver func()) {
	s.posted.add(postedMessage{msg: msg, recipients: recipients})
	return func() {
		if s.beforeDelivery != nil {
			s.beforeDelivery(msg)
		}
		s.deliverPosted(msg.ID)
	}
}

// deliverPosted sends every waiting message up to and including id, lowest
// first. When it returns, message id has been sent, by this handler or by
// another. Sending also what came before it is what keeps one stuck post from
// holding up the others: whoever posts next sends its message too. It stops at
// its own message, so that a stream of posts cannot keep one handler sending.
func (s *Server) deliverPosted(id int64) {
	s.posted.sending.Lock()
	defer s.posted.sending.Unlock()
	for {
		m, ok := s.posted.take(id)
		if !ok {
			return
		}
		s.deliverMessage(m)
	}
}

// deliverMessage sends one stored message to everyone who is told of a new
// message. Nothing in it waits: the hubs drop a subscriber whose buffer is
// full.
//
// A scoped message goes to its recipients' v2 sockets only: v0 and v1 and the
// Broadcaster seam cannot carry an audience. A channel-wide one goes to every
// version. v1 cannot say that a message is a reply or carry a guest's
// attribution (issue #705), so for those v2 sockets get the v2 envelope itself
// (BroadcastReply), which BroadcastMessageV1 would have lost.
func (s *Server) deliverMessage(m postedMessage) {
	// Not a request's context: the message may be another handler's, and a
	// poster who hangs up does not take it back.
	ctx := context.Background()
	msg := m.msg
	if msg.Audience != nil {
		s.hub.BroadcastMessageV2(ctx, messageV2FromStore(msg), m.recipients)
	} else {
		messageV1 := messageV1FromStore(msg)
		if msg.ThreadRootID != 0 || msg.GuestAuthor != nil {
			s.hub.BroadcastReply(ctx, messageV1, messageV2FromStore(msg))
		} else {
			s.hub.BroadcastMessageV1(ctx, messageV1)
		}
		messageV0 := messageV0FromStore(msg)
		s.hub.BroadcastMessage(ctx, messageV0)
		s.broadcaster.BroadcastMessage(ctx, messageV0)
	}
	s.events.notifyReadState(msg.ChannelID, msg.AuthorID)
	s.messageCommitted(msg.ChannelID, msg.ID, msg.AuthorID)
}
