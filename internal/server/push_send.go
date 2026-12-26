package server

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/njdaniel/conch/internal/server/push"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The Web Push sender's wiring (issue #1715; docs/design/mobile-notifications.md
// §5.6, §6.2). A committed message goes to two places: the events hub, which
// tells the sockets that are open, and the push sender, which tells the phones
// whose sign-ins asked to hear about it. messageCommitted and
// dmMessageCommitted tie those side effects to a new post in each context
// (TestNewMessagesReachPushThroughOneHelper). Both use the same wake queue,
// as does privateCallCommitted for a missed call (issue #2240) and for a
// call that rings or stops ringing (issue #2867).
//
// The post's part in push is one non-blocking send to a bounded channel
// (push.Sender.Enqueue). Whom to wake, the limits, the encryption and the
// request are the sender's goroutines'. With Web Push off there is no sender,
// the enqueue is a nil check, and no goroutine runs.

// messageCommitted is called once a new message has been committed, by every
// path that posts one, and by no path that edits, removes or reacts to one.
// It queues the message for the open sockets and for push. Neither waits:
// notifyMessage queues references for the subscribers' own goroutines, and the
// enqueue never blocks.
func (s *Server) messageCommitted(channelID, messageID, authorID int64) {
	s.events.notifyMessage(channelID, messageID, authorID)
	s.enqueueMessageWake(push.Post{ChannelID: channelID, MessageID: messageID, AuthorID: authorID})
}

// dmMessageCommitted is called for a newly committed DM, including one
// whose HTTP client has disconnected. A nonce replay is not a new post.
func (s *Server) dmMessageCommitted(ctx context.Context, msg store.DMMessage) {
	s.enqueueMessageWake(push.Post{ConversationID: msg.ConversationID, MessageID: msg.ID, AuthorID: msg.AuthorID})
	s.publishDMMessage(ctx, msg)
}

func (s *Server) enqueueMessageWake(post push.Post) {
	if s.pushSender != nil {
		s.pushSender.Enqueue(post)
	}
}

// privateCallCommitted is the store's post-commit callback for a call
// revision: it offers the revision to the participants' sockets and queues
// the callee's content-free wakes. The revision that made the attempt missed
// queues the missed-call wake (issue #2240), which is also its end of
// ringing. The ring (revision 1) queues a ring wake, and the one way out of
// ringing other than a timeout (revision 2: answered, declined, cancelled,
// revoked, failed) queues an end-of-ringing wake (issue #2867), so that a
// phone rings in the background and then stops. The store commits each
// revision once, so an attempt queues at most two wakes; whom each reaches
// is MissedCallPushTargets' or RingingCallPushTargets', asked again at send.
func (s *Server) privateCallCommitted(update store.PrivateCallUpdate) {
	s.person.publishPrivateCall(update)
	if post, ok := privateCallWake(update); ok {
		s.enqueueMessageWake(post)
	}
}

// privateCallWake is the wake a call revision queues, if any.
func privateCallWake(update store.PrivateCallUpdate) (push.Post, bool) {
	post := push.Post{
		ConversationID: update.ConversationID, AuthorID: update.CallerID,
		CallID: update.ID, CallRevision: update.Revision,
	}
	switch {
	case update.State == schema.PrivateCallStateMissed:
		return post, true
	case update.Revision == store.RingCallRevision && update.State == schema.PrivateCallStateRinging,
		update.Revision == store.RingEndCallRevision:
		post.CallRing = true
		return post, true
	}
	return push.Post{}, false
}

// pushSource gives the sender its targets and records what came of a send. It
// is the store behind the sender, and holds no target past a call.
type pushSource struct{ st *store.Store }

func (p pushSource) Targets(ctx context.Context, post push.Post, now time.Time) ([]push.Target, error) {
	var found []store.PushWakeTarget
	var err error
	switch {
	case post.CallID != "" && post.CallRing:
		found, err = p.st.RingingCallPushTargets(ctx, post.CallID, post.CallRevision, now)
	case post.CallID != "":
		found, err = p.st.MissedCallPushTargets(ctx, post.CallID, post.CallRevision, now)
	case post.ConversationID != 0:
		found, err = p.st.DMPushTargets(ctx, post.ConversationID, post.MessageID, now)
	default:
		found, err = p.st.PushTargets(ctx, post.ChannelID, post.MessageID, now)
	}
	if err != nil {
		return nil, err
	}
	out := make([]push.Target, len(found))
	for i, f := range found {
		out[i] = push.Target{
			RegistrationID: f.RegistrationID, PrincipalID: f.PrincipalID, Endpoint: f.Endpoint, P256DH: f.P256DH, Auth: f.Auth,
			LastWakeAt: f.LastWakeAt, LastFetchAt: f.LastFetchAt,
		}
	}
	return out, nil
}

func (p pushSource) MarkWake(ctx context.Context, id string, now time.Time) error {
	return p.st.MarkPushWake(ctx, id, now)
}

func (p pushSource) Live(ctx context.Context, id string, now time.Time) (bool, error) {
	return p.st.PushRegistrationLive(ctx, id, now)
}

func (p pushSource) Reject(ctx context.Context, id string, now time.Time) error {
	_, err := p.st.EndPushRegistrationRejected(ctx, id, now)
	return err
}

// pushObserver counts the sender's outcomes in the server's metrics.
type pushObserver struct{ m *serverMetrics }

func (o pushObserver) Wake(outcome string)  { o.m.pushWake(outcome) }
func (o pushObserver) Failure(class string) { o.m.pushFailure(class) }

// ValidatePushConfig checks the push settings that can be wrong: the TTL, the
// budget and the VAPID subject. Zero values are the defaults and are valid.
// Serve calls it before it binds anything, and conchd's flags call it so the
// start refuses with the flag's name.
func ValidatePushConfig(cfg PushConfig) error {
	if cfg.Expire != 0 {
		if err := push.ValidateExpire(cfg.Expire); err != nil {
			return fmt.Errorf("push expire: %w", err)
		}
	}
	if cfg.MaxPerMinute != 0 {
		if err := push.ValidateMaxPerMinute(cfg.MaxPerMinute); err != nil {
			return fmt.Errorf("push max per minute: %w", err)
		}
	}
	if err := push.ValidateSubject(cfg.VAPIDSubject); err != nil {
		return fmt.Errorf("push VAPID subject: %w", err)
	}
	return nil
}

// newPushSender builds the sender when Web Push is on, and returns nil when it
// is not (or when its settings are wrong, which Serve refuses before it gets
// here: a sender that cannot be made sends nothing). Nothing runs until
// startPushSender.
func (s *Server) newPushSender() *push.Sender {
	if !s.webPushOn() {
		return nil
	}
	cfg := s.cfg.Push
	client := cfg.client
	if client == nil {
		// The one client every send goes through: it pins addresses, follows
		// no redirect and honours no proxy.
		client = push.NewClient(cfg.Resolver, cfg.AllowPrivate)
	}
	var source push.Source = pushSource{st: s.store}
	if cfg.wrapSource != nil {
		source = cfg.wrapSource(source)
	}
	sender, err := push.NewSender(push.SenderConfig{
		Source:       source,
		Observer:     pushObserver{m: s.metrics},
		Client:       client,
		Key:          cfg.VAPID,
		Subject:      cfg.VAPIDSubject,
		AllowPrivate: cfg.AllowPrivate,
		Expire:       cfg.Expire,
		MaxPerMinute: cfg.MaxPerMinute,
		Host:         s.cfg.Host.pushWakeRate(),
		ShareKey:     s.cfg.ShareKey,
		Now:          func() time.Time { return s.now() },
		AfterFunc:    cfg.afterFunc,
		QueueSize:    cfg.queueSize,
	})
	if err != nil {
		slog.Error("push: the sender is off because its configuration is invalid", "error", err)
		return nil
	}
	return sender
}

// startPushSender starts the sender, if there is one, and returns the function
// that stops it and waits for its goroutines. Wakes still queued when it stops
// are dropped: a wake is a hint, and the feed is what the phone reads.
func (s *Server) startPushSender(ctx context.Context) func() {
	if s.pushSender == nil {
		return func() {}
	}
	s.pushSender.Start(ctx)
	return s.pushSender.Stop
}
