package main

import (
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
)

func TestObservedStopsAfterOpening(t *testing.T) {
	unmutedAt := time.Date(2026, time.December, 2, 12, 0, 0, 123456789, time.UTC)
	previousOpen := store.AuditEvent{ID: 10, Subject: "channel:1", Actor: "principal:2", Action: store.AuditVoiceTransmitUnreported, CreatedAt: unmutedAt.Add(-time.Second)}
	previousStop := store.AuditEvent{ID: 20, Subject: "channel:1", Actor: "principal:2", Action: store.AuditVoiceTransmitStopped, Detail: "source=observed reason=muted", CreatedAt: unmutedAt.Add(-time.Nanosecond)}
	currentOpen := store.AuditEvent{ID: 30, Subject: "channel:1", Actor: "principal:2", Action: store.AuditVoiceTransmitUnreported, CreatedAt: unmutedAt.Add(time.Millisecond)}
	currentStop := store.AuditEvent{ID: 40, Subject: "channel:1", Actor: "principal:2", Action: store.AuditVoiceTransmitStopped, Detail: "source=observed reason=muted", CreatedAt: unmutedAt.Add(2 * time.Millisecond)}
	tests := []struct {
		name            string
		events          []store.AuditEvent
		wantWindowStops int
		wantStopID      int64
	}{
		{
			name:            "previous stop earlier in the same millisecond",
			events:          []store.AuditEvent{previousOpen, previousStop, currentOpen},
			wantWindowStops: 1,
		},
		{
			name:            "current stop after previous stop",
			events:          []store.AuditEvent{previousOpen, previousStop, currentOpen, currentStop},
			wantWindowStops: 2,
			wantStopID:      currentStop.ID,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unreported, stops, started := selectTransmitRows(tt.events, "channel:1", "principal:2", unmutedAt)
			if len(unreported) != 1 || unreported[0].ID != currentOpen.ID || len(started) != 0 {
				t.Fatalf("selected openings = %v and started rows = %v, want only the current opening", unreported, started)
			}
			if len(stops) != tt.wantWindowStops {
				t.Fatalf("stops in the timestamp window = %d, want %d", len(stops), tt.wantWindowStops)
			}
			got := observedStopsAfter(unreported[0], stops)
			if tt.wantStopID == 0 {
				if len(got) != 0 {
					t.Fatalf("stops for the current opening = %v, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0].ID != tt.wantStopID {
				t.Fatalf("stops for the current opening = %v, want id %d", got, tt.wantStopID)
			}
		})
	}
}
