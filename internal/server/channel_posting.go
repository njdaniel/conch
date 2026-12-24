package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

var errAnnouncementRefused = errors.New("server: channel posting refused")

// errAgentActRefused is a write the store refused in its own transaction
// because the agent may not act now (store.ErrAgentMayNotAct, issue #3148),
// already audited by agentActRefusal. The MCP tools answer it as the gate's
// refusal, without reaching into the store themselves.
var errAgentActRefused = errors.New("server: the agent may not act now")

var errChannelAnnouncementOnly = &schema.Error{
	Code:    schema.ErrorCodeChannelAnnouncementOnly,
	Message: "Posting is restricted in this channel. Ask a channel manager or operator if you need to post.",
}

func requestPostingOrigin(r *http.Request) store.PostingOrigin {
	if _, ok := callerFrom(r.Context()); ok {
		return store.PostingAuthenticated
	}
	return store.PostingUnverified
}

// postingRefusal is used only after membership and, for replies, root
// visibility are established. The same rule runs again under the write lock.
func (s *Server) postingRefusal(ctx context.Context, channel store.Channel, authorID int64, origin store.PostingOrigin) *schema.Error {
	switch err := s.store.CheckChannelPosting(ctx, channel, authorID, origin); {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotChannelMember):
		return errChannelNotFound
	case errors.Is(err, store.ErrChannelArchived):
		return errChannelArchived
	case errors.Is(err, store.ErrChannelAnnouncementOnly):
		return errChannelAnnouncementOnly
	default:
		slog.ErrorContext(ctx, "channels: check posting policy failed", "error", err)
		return errInternal
	}
}
