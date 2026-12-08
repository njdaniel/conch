package server

import (
	"context"
	"errors"
	"log/slog"
)

// logStoreErr logs client cancellations at debug because the caller went away.
// Server-side deadlines and other store errors still warrant an error log.
func logStoreErr(ctx context.Context, msg string, err error) {
	level := slog.LevelError
	if errors.Is(err, context.Canceled) {
		level = slog.LevelDebug
	}
	slog.Log(ctx, level, msg, "error", err)
}
