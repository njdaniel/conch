package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// The bot binding fields (issue #2924, docs/design/server-chatbots.md
// §2.2(5)) are on the wire as the SDK infers them, not only in the Go
// validators: tools/list publishes in_reply_to and bot_revision on
// post_message and bot_revision on start_run, all optional, so an agent that
// is not a bot keeps calling both tools as before; and a call that gives only
// one half of a binding reaches validation and is refused there, storing
// nothing.
func TestMCPBotBindingOnTheWire(t *testing.T) {
	f := newInterventionFixture(t)

	type tool struct {
		Name        string `json:"name"`
		InputSchema struct {
			Properties map[string]struct {
				Type any `json:"type"`
			} `json:"properties"`
			Required []string `json:"required"`
		} `json:"inputSchema"`
	}
	var listed struct {
		Result struct {
			Tools []tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(mcpRPC(t, f.srv, f.botTok, "tools/list", nil), &listed); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"post_message": {"in_reply_to", "bot_revision"},
		"start_run":    {"bot_revision"},
	}
	for _, tl := range listed.Result.Tools {
		fields, ok := want[tl.Name]
		if !ok {
			continue
		}
		delete(want, tl.Name)
		for _, field := range fields {
			p, ok := tl.InputSchema.Properties[field]
			if !ok {
				t.Errorf("%s does not publish %s", tl.Name, field)
				continue
			}
			if p.Type != "integer" {
				t.Errorf("%s %s has type %v, want integer", tl.Name, field, p.Type)
			}
			if slices.Contains(tl.InputSchema.Required, field) {
				t.Errorf("%s requires %s; only a server bot gives it", tl.Name, field)
			}
		}
	}
	if len(want) != 0 {
		t.Fatalf("tools/list has no %v", want)
	}

	ctx := context.Background()
	messages := func() int {
		t.Helper()
		n, err := f.srv.store.CountMessages(ctx, f.general.ID)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	runs := func() int {
		t.Helper()
		return len(f.listedRunIDs(t, f.botTok, "general"))
	}
	beforeMessages, beforeRuns := messages(), runs()
	tests := []struct {
		name, tool string
		args       map[string]any
		wantMsg    string
	}{
		{"post_message with in_reply_to only", "post_message",
			map[string]any{"channel": "general", "body": "answer", "in_reply_to": f.whisper},
			"in_reply_to and bot_revision come together"},
		{"post_message with bot_revision only", "post_message",
			map[string]any{"channel": "general", "body": "answer", "bot_revision": 3},
			"in_reply_to and bot_revision come together"},
		{"post_message with a negative bot_revision", "post_message",
			map[string]any{"channel": "general", "body": "answer", "in_reply_to": f.whisper, "bot_revision": -1},
			"bot_revision must not be negative"},
		{"start_run with bot_revision only", "start_run",
			map[string]any{"session_id": f.sess, "channel": "general", "task": "answer", "bot_revision": 3},
			"bot_revision needs the message_id"},
		{"start_run with a negative bot_revision", "start_run",
			map[string]any{"session_id": f.sess, "channel": "general", "task": "answer", "message_id": f.whisper, "bot_revision": -1},
			"bot_revision must not be negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serr := mcpRefusal(t, f.srv, f.botTok, tt.tool, tt.args)
			if serr.Code != "invalid_request" || !strings.Contains(serr.Message, tt.wantMsg) {
				t.Errorf("%s = %s %q, want invalid_request %q", tt.tool, serr.Code, serr.Message, tt.wantMsg)
			}
		})
	}
	if n := messages() - beforeMessages; n != 0 {
		t.Errorf("refused posts stored %d messages", n)
	}
	if n := runs() - beforeRuns; n != 0 {
		t.Errorf("refused starts stored %d runs", n)
	}
}

// mcpRPC is one JSON-RPC call on srv's /mcp as the bearer of token; it
// returns the response body of a 200 and fails the test otherwise.
func mcpRPC(t *testing.T, srv *Server, token, method string, params any) []byte {
	t.Helper()
	call := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		call["params"] = params
	}
	body, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: http %d %s", method, rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

// mcpRefusal calls tool and returns the schema.Error it is refused with,
// failing the test if the call succeeds.
func mcpRefusal(t *testing.T, srv *Server, token, tool string, args map[string]any) schema.Error {
	t.Helper()
	raw := mcpRPC(t, srv, token, "tools/call", map[string]any{"name": tool, "arguments": args})
	var response struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatalf("%s: decode %s: %v", tool, raw, err)
	}
	if !response.Result.IsError {
		t.Fatalf("%s accepted %v: %s", tool, args, raw)
	}
	var serr schema.Error
	if len(response.Result.Content) == 0 || json.Unmarshal([]byte(response.Result.Content[0].Text), &serr) != nil || serr.Code == "" {
		t.Fatalf("%s: a refusal that is not a schema.Error: %s", tool, raw)
	}
	return serr
}
