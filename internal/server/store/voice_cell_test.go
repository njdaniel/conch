package store

import (
	"strings"
	"testing"
)

// Cell room prefixes (issue #3288; design multi-community 05 §5.1, D11).

// cellRoom is a room name of prefix's exact shape.
func cellRoom(prefix string) string { return prefix + strings.Repeat("a", voiceRoomSuffixLen) }

// TestCellVoiceRoomPrefix: a community's prefix is "conch-<id>-", from its
// opaque id; an id that cannot make a valid prefix is refused.
func TestCellVoiceRoomPrefix(t *testing.T) {
	for _, tt := range []struct {
		id, want string
		ok       bool
	}{
		{"ab", "conch-ab-", true},
		{"abc", "conch-abc-", true},
		{"c-1a2b3c4d", "conch-c-1a2b3c4d-", true},
		{"", "", false},
		{"AB", "", false},
		{"a_b", "", false},
		{"a/b", "", false},
		{strings.Repeat("a", 25), "conch-" + strings.Repeat("a", 25) + "-", true},
		{strings.Repeat("a", 26), "", false}, // 33 bytes
	} {
		t.Run(tt.id, func(t *testing.T) {
			got, err := CellVoiceRoomPrefix(tt.id)
			if (err == nil) != tt.ok || got != tt.want {
				t.Fatalf("CellVoiceRoomPrefix(%q) = %q, %v; want %q, ok=%v", tt.id, got, err, tt.want, tt.ok)
			}
		})
	}
}

// TestCellPrefixesNeverOverlap: of two cells whose prefixes share a
// leading substring ("conch-ab-", "conch-abc-"), and of a cell and the
// legacy shape, each prefix matches only its own rooms.
func TestCellPrefixesNeverOverlap(t *testing.T) {
	for _, tt := range []struct {
		prefix, room string
		want         bool
	}{
		{"conch-ab-", cellRoom("conch-ab-"), true},
		{"conch-abc-", cellRoom("conch-abc-"), true},
		{"conch-ab-", cellRoom("conch-abc-"), false},
		{"conch-abc-", cellRoom("conch-ab-"), false},
		{DefaultVoiceRoomPrefix, cellRoom("conch-ab-"), false},
		{"conch-ab-", cellRoom(DefaultVoiceRoomPrefix), false},
		{"conch-ab-", cellRoom("conch-staging-"), false},
	} {
		if got := IsVoiceRoomName(tt.prefix, tt.room); got != tt.want {
			t.Errorf("IsVoiceRoomName(%q, %q) = %v, want %v", tt.prefix, tt.room, got, tt.want)
		}
	}
}
