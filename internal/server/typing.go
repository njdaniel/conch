package server

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Typing indicators (issue #1829). A sender says that it is writing a
// message; whoever could read that message is told so on the events socket,
// and nobody else is told anything.
//
// The rule every line here serves: nobody outside a draft's audience may
// learn that the draft exists.
//
//   - The signal is held to the checks of the post it announces: the same
//     gates (channelForCaller, channelForAudience, channelForReply), then the
//     store's own post rules (store.TypingAudience), with the post's answers.
//   - The hub wakes only the sockets of the audience. A socket outside it has
//     nothing queued, builds nothing and sends nothing: no frame, no empty
//     frame, no roster.
//   - Each socket asks the store again, when it is about to send, whether the
//     draft would reach its reader (store.TypingReaches). Between the signal
//     and the frame a reader can lose the channel, a net or a thread.
//   - An accepted signal answers 204, always: not whether anyone was told,
//     and not that it was dropped as one too many.
//   - An accepted signal is not stored, audited, logged or handed to the
//     Broadcaster, and leaves no line in the caller's problem report
//     (requestIDMiddleware). The request metrics count the route as they
//     count every route: nobody and no channel is named.
//
// People and agents are on one footing: an agent sends what its manifest lets
// it post, out of the same budget, and receives on an events socket what it
// may read; no frame says which of the two is writing. An agent its manifest
// or a net refuses is audited as for the post, since every such refusal is. A
// person's refusal is not, a guest's whisper included, which a post audits. A
// guest sends and receives within its history bound (Q2).
//
// A profiled server bot sends none (bot_contract.go): its post is bound to
// the message it answers, which a signal does not name.
//
// Blocks change nothing here, as they change nothing about who is sent a
// message (docs/design/blocks.md): a blocked sender's typing is sent to the
// blocker, whose own client does not show it, and the blocked sender can tell
// no difference.

// typingRoute is the route's pattern, which the request trace leaves out.
const typingRoute = "POST /v2/channels/{channel}/typing"

const (
	// typingExpiry is how long a client shows a signal nothing followed. A
	// client that is still writing says so again well inside it.
	typingExpiry = 8 * time.Second
	// typingMinInterval is the least time between two signals of one
	// credential for one audience. One that comes sooner is dropped.
	typingMinInterval = 3 * time.Second
	// maxTypingDrafts is how many audiences one credential may be writing to
	// within typingExpiry. A client has a composer or two open; a loop over
	// every possible whisper list is held to this.
	maxTypingDrafts = 8
	// maxTypingOwed is how many senders' typing waits for one slow socket.
	// Past it a signal is dropped, never the socket: this queue is its own
	// so that typing cannot fill the one that holds messages.
	maxTypingOwed = 32
)

var errTypingRequiresAuth = &schema.Error{Code: schema.ErrorCodeTypingRequiresAuth, Message: "a typing signal requires authentication"}

// handleTyping serves POST /v2/channels/{channel}/typing. Its checks are
// handlePostMessageV2's, in that order and with its answers, for the parts of
// a post a signal has.
func (s *Server) handleTyping(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := callerFrom(ctx)
	credentialID, haveCredential := credentialIDFrom(ctx)
	if !ok || !haveCredential {
		writeError(w, http.StatusBadRequest, errTypingRequiresAuth.Code, errTypingRequiresAuth.Message)
		return
	}
	var req schema.TypingRequestV1
	if !s.decodePostRequest(w, r, &req) {
		return
	}
	draft := store.TypingDraft{AuthorID: caller.ID, ThreadRootID: req.ThreadRootID}
	if req.ThreadRootID != 0 && req.Audience != nil {
		writeError(w, http.StatusBadRequest, errThreadAudience.Code, errThreadAudience.Message)
		return
	}
	if req.Audience != nil {
		if caller.IsGuest() && req.Audience.Kind == schema.AudienceKindPrincipals {
			// The post's answer without its audit row.
			writeError(w, http.StatusForbidden, schema.ErrorCodeGuestNotAllowed, guestWhisperRefusal)
			return
		}
		if err := req.Audience.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_audience", err.Error())
			return
		}
		audience := req.Audience.Normalize(caller.ID)
		if audience.Kind == schema.AudienceKindPrincipals && len(audience.PrincipalIDs) < 2 {
			writeError(w, http.StatusBadRequest, "invalid_audience", whisperNeedsRecipient)
			return
		}
		draft.Audience = &audience
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var channel store.Channel
	switch {
	case req.ThreadRootID > 0:
		channel, ok = s.channelForReply(w, r, caller.ID, req.ThreadRootID)
	case draft.Audience != nil:
		channel, ok = s.channelForAudience(w, r, *draft.Audience)
	default:
		channel, ok = s.channelForCaller(w, r, r.PathValue("channel"), schema.CapabilityMessagesPost, schema.ChannelPermissionPost)
	}
	if !ok {
		return
	}
	draft.ChannelID = channel.ID
	recipients, scoped, err := s.store.TypingAudience(ctx, draft)
	if serr := s.scopedPostRefusal(ctx, err, channel.ID, caller.ID, agentSubjectFor(r, caller)); serr != nil {
		writeError(w, scopedPostStatus(serr.Code), serr.Code, serr.Message)
		return
	}
	// The limit comes after the checks, so that a signal which is one too
	// many and may not be sent is still refused as the post would be.
	if s.typingLimits.take(credentialID, draft, req.Stopped, s.now()) {
		sig := typingSignal{draft: draft, stopped: req.Stopped, until: s.now().Add(typingExpiry)}
		s.events.notifyTyping(sig, recipients, scoped)
	}
	w.WriteHeader(http.StatusNoContent)
}

// typingSignal is one accepted signal on its way to the sockets of its
// audience.
type typingSignal struct {
	draft   store.TypingDraft
	stopped bool
	// until is when a client stops showing it; past it, it is not sent.
	until time.Time
}

// typingDraftKey names a draft among those of one credential.
type typingDraftKey struct {
	channelID, threadRootID int64
	audience                string
}

func typingKey(d store.TypingDraft) typingDraftKey {
	key := typingDraftKey{channelID: d.ChannelID, threadRootID: d.ThreadRootID}
	if d.Audience == nil {
		return key
	}
	ids := make([]string, len(d.Audience.PrincipalIDs))
	for i, id := range d.Audience.PrincipalIDs {
		ids[i] = strconv.FormatInt(id, 10)
	}
	key.audience = string(d.Audience.Kind) + ":" + strconv.FormatInt(d.Audience.NetID, 10) + ":" + strings.Join(ids, ",")
	return key
}

// typingDraftState is a draft's last accepted signal.
type typingDraftState struct {
	started time.Time
	// open is false once the draft was said to have stopped.
	open bool
}

// typingLimiter holds each credential to one signal per draft every
// typingMinInterval, and to maxTypingDrafts drafts at a time. In memory only,
// and only for as long as a signal is shown: it is no record of who wrote to
// whom.
type typingLimiter struct {
	mu     sync.Mutex
	drafts map[int64]map[typingDraftKey]typingDraftState // by credential
	swept  time.Time
}

func newTypingLimiter() *typingLimiter {
	return &typingLimiter{drafts: make(map[int64]map[typingDraftKey]typingDraftState)}
}

func dropExpiredTyping(drafts map[typingDraftKey]typingDraftState, now time.Time) {
	for key, st := range drafts {
		if now.Sub(st.started) >= typingExpiry {
			delete(drafts, key)
		}
	}
}

// take reports whether the signal goes on. A "stopped" goes on exactly once
// after an accepted signal, whatever the interval: it ends one that was
// counted, and without it the audience would see them writing until the
// expiry.
func (l *typingLimiter) take(credentialID int64, d store.TypingDraft, stopped bool, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.swept) >= typingExpiry {
		l.swept = now
		for credential, drafts := range l.drafts {
			dropExpiredTyping(drafts, now)
			if len(drafts) == 0 {
				delete(l.drafts, credential)
			}
		}
	}
	drafts, key := l.drafts[credentialID], typingKey(d)
	st, known := drafts[key]
	live := known && now.Sub(st.started) < typingExpiry
	if stopped {
		if !live || !st.open {
			return false
		}
		drafts[key] = typingDraftState{started: st.started}
		return true
	}
	if known && now.Sub(st.started) < typingMinInterval {
		return false
	}
	if !known && len(drafts) >= maxTypingDrafts {
		// Those that ran out since the sweep do not count.
		if dropExpiredTyping(drafts, now); len(drafts) >= maxTypingDrafts {
			return false
		}
	}
	if drafts == nil {
		drafts = make(map[typingDraftKey]typingDraftState)
		l.drafts[credentialID] = drafts
	}
	drafts[key] = typingDraftState{started: now, open: true}
	return true
}

// notifyTyping owes sig to the sockets open on its channel whose principal is
// in the audience: recipients when the draft is scoped, else everyone. The
// author's own sockets are not among them. A socket outside the audience is
// not touched, not even woken.
func (h *eventsHub) notifyTyping(sig typingSignal, recipients []int64, scoped bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.channelID != sig.draft.ChannelID || sub.principalID == sig.draft.AuthorID {
			continue
		}
		if scoped && !slices.Contains(recipients, sub.principalID) {
			continue
		}
		sub.oweTyping(sig)
	}
}

// oweTyping queues sig, in place of an earlier one of the same sender in the
// same view, of which a client shows only the last. h.mu must be held.
func (sub *eventsSub) oweTyping(sig typingSignal) {
	for i, owed := range sub.typing {
		if owed.draft.AuthorID == sig.draft.AuthorID && owed.draft.ThreadRootID == sig.draft.ThreadRootID {
			sub.typing[i] = sig
			sub.signal()
			return
		}
	}
	if len(sub.typing) >= maxTypingOwed {
		return
	}
	sub.typing = append(sub.typing, sig)
	sub.signal()
}

// takeTyping returns the typing owed and empties it.
func (sub *eventsSub) takeTyping() []typingSignal {
	sub.hub.mu.Lock()
	defer sub.hub.mu.Unlock()
	owed := sub.typing
	sub.typing = nil
	if sub.gone {
		return nil
	}
	return owed
}

// sendTyping sends sig as a conch.typing.v1 frame, if it still reaches this
// reader and has not run out. It reports false when the socket is closed. A
// store that cannot tell sends nothing and keeps the socket: a hint is not
// worth a reconnect.
func (e *eventsStream) sendTyping(ctx context.Context, sig typingSignal) bool {
	if hook := e.s.typingBeforeRead; hook != nil {
		hook()
	}
	reaches, err := e.s.store.TypingReaches(ctx, sig.draft, readerFor(e.r, apiV2))
	if err != nil {
		if ctx.Err() != nil {
			return e.failed(ctx, "check a typing signal", err)
		}
		slog.ErrorContext(ctx, "events ws: could not check a typing signal", "channel", e.channel.ID, "error", err)
		return true
	}
	if !reaches {
		return true
	}
	var left time.Duration
	if !sig.stopped {
		if left = sig.until.Sub(e.s.now()); left < time.Millisecond {
			return true
		}
		left = min(left, typingExpiry)
	}
	return e.sendDoc(ctx, schema.TypingV1{
		Schema:       schema.TypingSchemaV1,
		ChannelID:    sig.draft.ChannelID,
		PrincipalID:  sig.draft.AuthorID,
		ThreadRootID: sig.draft.ThreadRootID,
		ExpiresInMS:  left.Milliseconds(),
	})
}
