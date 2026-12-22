package server

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

// handleListChannelNotices serves GET /v1/channels/{channel}/notices
// ?after=<id>&limit=<n> (issue #3189, server-chatbots.md §2.5): one forward
// page of the channel's server-written notices, oldest first, as
// schema.ListChannelNoticesResponseV1. The gate is the message history's
// (channelForCaller): a live member, and for an agent messages.read with
// read in the channel; anyone else, and an unknown channel, get the one
// channel-not-found 404. A member held to a history bound sees the notices
// written since its membership began. A profiled bot is refused the route
// (bot_refuse): notices are never a bot's input. The same documents go out
// live on the channel's events socket.
func (s *Server) handleListChannelNotices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channel, ok := s.channelForCaller(w, r, r.PathValue("channel"), schema.CapabilityMessagesRead, schema.ChannelPermissionRead)
	if !ok {
		return
	}
	after, err := nonNegativeQueryInt64(r, "after", 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "after must be a non-negative integer")
		return
	}
	limit := schema.MaxChannelNoticesPage
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > schema.MaxChannelNoticesPage {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be an integer from 1 to "+strconv.Itoa(schema.MaxChannelNoticesPage))
			return
		}
		limit = n
	}
	page, err := s.store.ListChannelNotices(ctx, channel.ID, readerFor(r, apiV2), after, limit)
	if err != nil {
		slog.ErrorContext(ctx, "notices: list failed", "channel", channel.ID, "error", err)
		writeInternalError(w)
		return
	}
	resp := schema.ListChannelNoticesResponseV1{Notices: page.Notices, NextAfter: page.NextAfter}
	if err := resp.Validate(); err != nil {
		slog.ErrorContext(ctx, "notices: built an invalid page", "channel", channel.ID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
