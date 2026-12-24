package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/hub"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// A profiled bot's /v2/ws stream (issue #2926, server-chatbots.md §2.2(2),
// §2.2(3) and §2.4). The bot connects only with /v2/ws?channel=X&resume=1;
// conchd holds its checkpoint (a cursor per bot and channel, keyed to the
// membership's epoch) and never sends it a numeric mark. Every frame, live
// or swept, passes the frame gate (store.BotFrame, store.BotSweep) and the
// send check of the bot gate generation (botGate) before it is written.

const (
	// defaultBotSweepInterval is how often a bot socket sweeps its channel
	// after the first sweep (design §2.4: every 60 s).
	defaultBotSweepInterval = 60 * time.Second
	// botSweepPageSize is the rows one sweep page reads.
	botSweepPageSize = 100
)

// botStreamHooks lets a test act at chosen points of a bot stream, and of a
// bot's reply. Every field is nil outside tests.
type botStreamHooks struct {
	// beforeReply runs in postBotReply after the handler's manifest check
	// and before the reply's transaction, with the trigger's id.
	beforeReply func(triggerID int64)
	// afterSubscribe runs after the hub subscription is registered and
	// before the tail is read (the bootstrap's B).
	afterSubscribe func()
	// afterGate runs after a frame passed the store gate and before the send
	// check, with the frame's id.
	afterGate func(id int64)
	// beforeWrite runs after a frame passed the send check and before it is
	// written, with the frame's id: the window in which a change can commit
	// and leave the frame of the old generation in flight.
	beforeWrite func(id int64)
	// swept runs after each sweep, with the channel and the cursor it left.
	swept func(channelID, cursor int64)
}

// botStream is one bot socket's state.
type botStream struct {
	s         *Server
	conn      *websocket.Conn
	sub       *hub.SubscriptionV2
	botID     int64
	channelID int64
	epoch     int64
	// floor is B at bootstrap, the stored cursor on resume, and the cursor
	// after each sweep that advanced it: a live frame at or below it is
	// dropped (design §2.4).
	floor int64
	// cursor is the stored cursor as this socket last wrote or read it.
	cursor int64
	// sent is every id above floor this socket wrote; it is pruned to above
	// floor whenever the floor moves.
	sent map[int64]struct{}
}

// botStreamRefused checks a profiled bot's /v2/ws request before anything is
// subscribed: resume=1 is required and after is refused with bot_route
// (design §2.4), audited. It reports whether it wrote a refusal.
func (s *Server) botStreamRefused(w http.ResponseWriter, r *http.Request, botID int64) bool {
	q := r.URL.Query()
	if q.Has("after") {
		s.refuseBot(w, r, botID, &schema.Error{Code: schema.ErrorCodeBotRoute, Message: "a server bot resumes with resume=1; after is refused"})
		return true
	}
	if q.Get("resume") != "1" {
		writeError(w, http.StatusBadRequest, "invalid_request", "a server bot connects with resume=1")
		return true
	}
	return false
}

// botStreamAdmit is a bot socket's admission past the membership and manifest
// checks, before the upgrade: the bot's standing in the channel (a disabled
// or hosted bot is refused; a policy that turns it away, or an archived
// channel, admits a socket that is sent nothing), then the membership epoch
// and the cursor, bootstrapped at the tail B on the first subscription. The
// hub subscription is already registered, so B is read after it (design
// §2.4). ok is false when it wrote a refusal.
func (s *Server) botStreamAdmit(w http.ResponseWriter, r *http.Request, sub *hub.SubscriptionV2, botID, channelID int64) (*botStream, bool) {
	ctx := r.Context()
	err := s.store.BotStanding(ctx, botID, channelID)
	if errors.Is(err, store.ErrBotPolicyOff) || errors.Is(err, store.ErrBotNotInvoked) {
		err = nil
	}
	if cerr, refused := s.botRefused(ctx, botID, r.Pattern, schema.CapabilityMessagesRead, channelID, err); refused {
		writeCallError(w, cerr)
		return nil, false
	}
	if err != nil {
		slog.ErrorContext(ctx, "bots: check bot standing failed", "principal", botID, "error", err)
		writeInternalError(w)
		return nil, false
	}
	epoch, err := s.store.BotMembershipEpoch(ctx, botID, channelID)
	if errors.Is(err, store.ErrNotChannelMember) {
		writeChannelNotFound(w)
		return nil, false
	}
	if err != nil {
		slog.ErrorContext(ctx, "bots: read membership epoch failed", "principal", botID, "error", err)
		writeInternalError(w)
		return nil, false
	}
	if h := s.botHooks.afterSubscribe; h != nil {
		h()
	}
	cursor, _, err := s.store.BotCursorStart(ctx, botID, channelID, epoch, s.now())
	if errors.Is(err, store.ErrBotCursorStale) {
		// The membership changed since the epoch read: removed (the drop
		// closes the subscription) or re-added. Either way, not this socket.
		writeChannelNotFound(w)
		return nil, false
	}
	if err != nil {
		slog.ErrorContext(ctx, "bots: start bot cursor failed", "principal", botID, "error", err)
		writeInternalError(w)
		return nil, false
	}
	return &botStream{s: s, sub: sub, botID: botID, channelID: channelID, epoch: epoch,
		floor: cursor, cursor: cursor, sent: make(map[int64]struct{})}, true
}

// run streams to the bot until the socket ends: a sweep right after the
// upgrade (the replay of the rows after the stored cursor), then live frames
// and a sweep every botSweepInterval.
func (b *botStream) run(ctx context.Context, conn *websocket.Conn, credID int64, recheck <-chan time.Time) {
	b.conn = conn
	s := b.s
	interval := s.botSweepInterval
	if interval <= 0 {
		interval = defaultBotSweepInterval
	}
	if !b.sweep(ctx) {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		fanOutGive(ctx) // see streamWSV2
		select {
		case <-ctx.Done():
			closeWS(ctx, conn, schema.SocketCloseClient, websocket.StatusNormalClosure, "")
			return
		case <-recheck:
			if !s.credentialStillValid(ctx, conn, credID) {
				return
			}
		case <-ticker.C:
			if !b.sweep(ctx) {
				return
			}
		case msg, ok := <-b.sub.Messages():
			fanOutTake(ctx)
			if !ok {
				s.closeDropped(ctx, conn, b.channelID, b.botID, credID)
				return
			}
			if !b.live(ctx, msg) {
				return
			}
		}
	}
}

// live handles one hub frame. Only an original is a trigger: an edit or a
// tombstone is not delivered to a bot (it answers a message once, and the
// context route reads the current text), nor an original whose message has
// been edited by the time it is gated. A frame at or below the floor, or
// already sent, is dropped. It reports false when it closed the socket.
func (b *botStream) live(ctx context.Context, msg schema.MessageV2) bool {
	if msg.ID <= b.floor || msg.EditedAt != nil || msg.Removed {
		return true
	}
	if _, done := b.sent[msg.ID]; done {
		return true
	}
	stamp := b.s.bots.snapshot()
	m, err := b.s.store.BotFrame(ctx, b.botID, b.channelID, msg.ID)
	switch {
	case errors.Is(err, store.ErrBotNotInvoked), errors.Is(err, store.ErrBotTriggerNotFound), errors.Is(err, store.ErrBotPolicyOff):
		return true
	case err != nil:
		return b.closeRefused(ctx, err)
	case !m.EditedAt.IsZero():
		// Edited since it was posted: judged as the sweep judges it, not a
		// trigger, so an edit that adds a mention is never delivered.
		return true
	}
	if h := b.s.botHooks.afterGate; h != nil {
		h(m.ID)
	}
	if !b.sendable(stamp) {
		// Gated across a change to the gate's inputs: discarded. If the
		// frame still passes after the change, the next sweep delivers it.
		return true
	}
	return b.write(ctx, m)
}

// sweep is the gated store sweep (design §2.4): the rows in (cursor, tail]
// that pass the gate and this socket has not sent are written, and only
// then is the cursor advanced, epoch-conditionally, to what the sweep
// examined. A page with a frame discarded by the send check, or read while
// a change was in flight, does not advance the cursor: the next sweep reads
// it again. It reports false when it closed the socket.
func (b *botStream) sweep(ctx context.Context) bool {
	s := b.s
	tail, err := s.store.BotTail(ctx, b.channelID)
	if err != nil {
		slog.ErrorContext(ctx, "bots: read channel tail failed", "channel", b.channelID, "error", err)
		closeWS(ctx, b.conn, schema.SocketCloseError, websocket.StatusInternalError, "sweep failed")
		return false
	}
	from := b.cursor
	for from < tail {
		stamp := s.bots.snapshot()
		frames, examined, err := s.store.BotSweep(ctx, b.botID, b.channelID, from, tail, botSweepPageSize, s.now().Add(-store.BotStaleTrigger))
		if err != nil {
			return b.closeRefused(ctx, err)
		}
		clean := true
		for _, m := range frames {
			if _, done := b.sent[m.ID]; done {
				continue
			}
			if h := s.botHooks.afterGate; h != nil {
				h(m.ID)
			}
			if !b.sendable(stamp) {
				clean = false
				continue
			}
			if !b.write(ctx, m) {
				return false
			}
		}
		if !clean || !s.bots.current(stamp) {
			break
		}
		switch err := s.store.AdvanceBotCursor(ctx, b.botID, b.channelID, b.epoch, examined, s.now()); {
		case errors.Is(err, store.ErrBotCursorStale):
			closeWS(ctx, b.conn, schema.SocketCloseRemoved, websocket.StatusPolicyViolation, "no longer a member of this channel")
			return false
		case err != nil:
			slog.ErrorContext(ctx, "bots: advance bot cursor failed", "principal", b.botID, "error", err)
			closeWS(ctx, b.conn, schema.SocketCloseError, websocket.StatusInternalError, "sweep failed")
			return false
		}
		b.cursor, b.floor = examined, examined
		for id := range b.sent {
			if id <= b.floor {
				delete(b.sent, id)
			}
		}
		from = examined
	}
	if h := s.botHooks.swept; h != nil {
		h(b.channelID, b.cursor)
	}
	return true
}

// sendable is the send check (design §2.2(3)): the subscription is still
// held and no change to the gate's inputs began since stamp, or is in
// flight.
func (b *botStream) sendable(stamp botGateStamp) bool {
	return b.sub.Live() && b.s.bots.current(stamp)
}

// write sends m as the store holds it, and records it sent. It is called
// right after the send check passed: a change that commits between the two
// can leave this one frame, of the old generation, written, and no other
// (TestBotStreamCommitBeforeWriteLeavesOneFrame).
func (b *botStream) write(ctx context.Context, m store.Message) bool {
	if h := b.s.botHooks.beforeWrite; h != nil {
		h(m.ID)
	}
	if err := writeWSMessageV2(ctx, b.conn, messageV2FromStore(m)); err != nil {
		closeWS(ctx, b.conn, schema.SocketCloseError, websocket.StatusInternalError, "write failed")
		_ = b.conn.CloseNow()
		return false
	}
	b.sent[m.ID] = struct{}{}
	return true
}

// closeRefused closes the socket for a gate refusal that is about the bot
// and the channel, not one frame: disabled, hosted, no longer a member or
// granted read, unprofiled. A store failure closes it too (fail closed).
func (b *botStream) closeRefused(ctx context.Context, err error) bool {
	switch {
	case errors.Is(err, store.ErrBotDisabled), errors.Is(err, store.ErrBotUnbound):
		closeWS(ctx, b.conn, schema.SocketCloseRevoked, websocket.StatusPolicyViolation, "this bot can no longer read")
	case errors.Is(err, store.ErrBotHostedUnavailable):
		closeWS(ctx, b.conn, schema.SocketCloseRemoved, websocket.StatusPolicyViolation, "hosted bots receive nothing on this server yet")
	case errors.Is(err, store.ErrNotChannelMember):
		closeWS(ctx, b.conn, schema.SocketCloseRemoved, websocket.StatusPolicyViolation, "no longer a member of this channel")
	case errors.Is(err, store.ErrBotNoReadGrant):
		closeWS(ctx, b.conn, schema.SocketCloseRemoved, websocket.StatusPolicyViolation, "manifest no longer permits reading this channel")
	default:
		slog.ErrorContext(ctx, "bots: gate frame failed", "principal", b.botID, "error", err)
		closeWS(ctx, b.conn, schema.SocketCloseError, websocket.StatusInternalError, "gate failed")
	}
	return false
}
