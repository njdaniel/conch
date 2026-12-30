package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestMain gives the test binary a default logger of its own. Many tests
// swap slog's default for a buffer and put the old one back at their end.
// With slog's built-in default that does not undo the swap: the built-in one
// writes through package log, whose output the swap has turned to the buffer
// too, so from the first such test on every later line of the run was lost.
// That is why CI could not say what was behind a 500 (issue #3629).
func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	os.Exit(m.Run())
}

// TestLogComesBackAfterACapture: a test that captured the log leaves nothing
// of it behind for the tests after it.
func TestLogComesBackAfterACapture(t *testing.T) {
	var logs *logCapture
	t.Run("captures", func(t *testing.T) {
		logs = captureLogs(t)
		slog.Info("logtest: during")
	})
	slog.Info("logtest: after")
	if got := logs.buf.String(); !strings.Contains(got, "logtest: during") || strings.Contains(got, "logtest: after") {
		t.Errorf("captured %q, want the line logged during the capture and none after it", got)
	}
}

// TestWriteFailureLogsItsCauseOnce: a message or member write the store
// refuses answers a bare 500, and the cause is in the server's log in exactly
// one line, without the message's text, a name or a token (issue #3629).
func TestWriteFailureLogsItsCauseOnce(t *testing.T) {
	const text = "wording-of-the-message"
	tests := []struct {
		name, method, path, body string
		table, event             string
		root                     bool
	}{
		{name: "post v0", method: "POST", path: "/v0/channels/alpha/messages", body: `{"body":"` + text + `"}`, table: "messages", event: "INSERT"},
		{name: "post v1", method: "POST", path: "/v1/channels/alpha/messages", body: `{"body":"` + text + `"}`, table: "messages", event: "INSERT"},
		{name: "post v2", method: "POST", path: "/v2/channels/alpha/messages", body: `{"body":"` + text + `"}`, table: "messages", event: "INSERT"},
		{name: "whisper", method: "POST", path: "/v2/channels/alpha/messages",
			body: `{"body":"` + text + `","audience":{"kind":"principals","principal_ids":[%d]}}`, table: "messages", event: "INSERT"},
		{name: "add member", method: "PUT", path: "/v1/channels/alpha/members/%d", table: "channel_members", event: "INSERT", root: true},
		{name: "remove member", method: "DELETE", path: "/v1/channels/alpha/members/%d", table: "channel_members", event: "DELETE", root: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newMemberFixture(t)
			// The target is carol, a member except where she is to be added.
			if tt.name != "add member" {
				if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/alpha/members/%d", f.carol.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
					t.Fatalf("add carol = %d %s", rec.Code, rec.Body)
				}
			}
			injectFailure(t, f.srv, "refuse_write", "CREATE TRIGGER refuse_write BEFORE "+tt.event+" ON "+tt.table+
				" BEGIN SELECT RAISE(ABORT, 'refused-by-the-test'); END")
			logs := captureLogs(t)
			path, body, token := tt.path, tt.body, f.aliceTok
			if strings.Contains(path, "%d") {
				path = fmt.Sprintf(path, f.carol.ID)
			}
			if strings.Contains(body, "%d") {
				body = fmt.Sprintf(body, f.carol.ID)
			}
			if tt.root {
				token = f.rootTok
			}
			rec := f.do(t, tt.method, path, token, body)
			if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "refused-by-the-test") {
				t.Fatalf("answer = %d %s, want a bare 500", rec.Code, rec.Body)
			}
			got := logs.buf.String()
			if n := strings.Count(got, "level=ERROR"); n != 1 {
				t.Errorf("%d error lines, want 1:\n%s", n, got)
			}
			if n := strings.Count(got, "refused-by-the-test"); n != 1 {
				t.Errorf("the cause is logged %d times, want once:\n%s", n, got)
			}
			for _, secret := range []string{text, "alice", "carol", token} {
				if strings.Contains(got, secret) {
					t.Errorf("the log holds %q:\n%s", secret, got)
				}
			}
		})
	}
}
