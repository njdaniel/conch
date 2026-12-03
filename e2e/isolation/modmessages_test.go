package main

import (
	"encoding/json"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestMessagePageNamesID(t *testing.T) {
	const whisperID = 37
	for _, tc := range []struct {
		name string
		body string
		leak bool
	}{
		{"matching author id", `{"messages":[{"id":42,"author_id":37,"body":"visible message"}]}`, false},
		{"message id with matching suffix", `{"messages":[{"id":137,"body":"visible message"}]}`, false},
		{"whisper tombstone", `{"messages":[{"id":37,"removed":true}]}`, true},
		{"reply to the whisper", `{"messages":[{"id":42,"thread_root_id":37}]}`, true},
		{"cursor names the whisper", `{"messages":[],"next_after":37}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var page schema.ListMessagesResponseV2
			if err := json.Unmarshal([]byte(tc.body), &page); err != nil {
				t.Fatal(err)
			}
			if got := messagePageNamesID(page, whisperID); got != tc.leak {
				t.Errorf("messagePageNamesID(%s, %d) = %t, want %t", tc.body, whisperID, got, tc.leak)
			}
		})
	}
}
