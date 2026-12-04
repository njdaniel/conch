package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestLogStoreErr(t *testing.T) {
	const msg = "voice: find channel failed"
	for _, tc := range []struct {
		name  string
		cause error
		level slog.Level
	}{
		{"canceled", context.Canceled, slog.LevelDebug},
		{"store failure", errors.New("database is closed"), slog.LevelError},
		{"deadline exceeded", context.DeadlineExceeded, slog.LevelError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			err := fmt.Errorf("store: find channel %q: %w", "general", tc.cause)
			logStoreErr(t.Context(), msg, err)

			got := logs.buf.String()
			if strings.Count(got, "\n") != 1 || !strings.Contains(got, " level="+tc.level.String()+" ") {
				t.Errorf("logs = %q, want one %s record", got, tc.level)
			}
		})
	}
}
