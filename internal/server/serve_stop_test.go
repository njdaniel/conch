package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// stopFixture is a community on disk that can be served, stopped and served
// again, as conchd's process does with its database: bob decides, the agent
// asks and waits.
type stopFixture struct {
	path               string
	cfg                Config
	channel            store.Channel
	bob, agent         store.Principal
	bobToken, agentTok string
}

// served is one run of Serve on the fixture's database.
type served struct {
	srv  *Server
	base string
	stop context.CancelFunc
	done chan error
}

func newStopFixture(t *testing.T, ntfy string) *stopFixture {
	t.Helper()
	ctx := context.Background()
	f := &stopFixture{path: filepath.Join(t.TempDir(), "conch.db")}
	f.cfg = Config{AuthMode: AuthRequired, DataDir: t.TempDir(), Listen: "127.0.0.1:0", Version: "test", MaxUploadBytes: 64 << 20,
		Ntfy: approvals.NtfyConfig{Server: ntfy, ApprovalsTopic: "approvals", UrgentTopic: "urgent", Timeout: 5 * time.Second}}
	st, err := store.Open(ctx, f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	srv := New(f.cfg, st)
	if _, _, _, err := st.BootstrapOperator(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	if f.channel, err = st.CreateChannel(ctx, "ops"); err != nil {
		t.Fatal(err)
	}
	join := func(kind store.PrincipalKind, name string) (store.Principal, string) {
		t.Helper()
		p, err := st.CreatePrincipal(ctx, kind, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := st.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddChannelMember(ctx, "system", f.channel.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		return p, tok
	}
	f.bob, f.bobToken = join(store.PrincipalHuman, "bob")
	f.agent, f.agentTok = join(store.PrincipalAgent, "helper")
	setAgentManifest(t, srv, f.agent.ID, nil, f.channel.ID)
	return f
}

// serve opens the database and serves it. prepare, when not nil, changes the
// Server before it serves.
func (f *stopFixture) serve(t *testing.T, prepare func(*Server)) *served {
	t.Helper()
	st, err := store.Open(context.Background(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	s := &served{srv: New(f.cfg, st), done: make(chan error, 1)}
	if prepare != nil {
		prepare(s.srv)
	}
	if err := s.srv.Listen(); err != nil {
		t.Fatal(err)
	}
	s.base = "http://" + s.srv.Addr()
	ctx, cancel := context.WithCancel(context.Background())
	s.stop = cancel
	go func() {
		err := s.srv.Serve(ctx)
		_ = st.Close()
		s.done <- err
	}()
	t.Cleanup(cancel)
	return s
}

// wantStopped waits for Serve and wants no error within limit of the stop.
func (s *served) wantStopped(t *testing.T, since time.Time, limit time.Duration) {
	t.Helper()
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatalf("Serve = %v after a stop that was asked for, want nil", err)
		}
		if took := time.Since(since); took > limit {
			t.Errorf("the stop took %v, want at most %v", took, limit)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Serve never returned")
	}
}

// agentTool is one tools/call over the network, with no testing.T so that a
// goroutine can use it. out is the tool's structured answer.
func (f *stopFixture) agentTool(base, tool string, arguments map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+f.agentTok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var answer struct {
		Result struct {
			IsError           bool            `json:"isError"`
			StructuredContent json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("%s: %d %s: %w", tool, resp.StatusCode, raw, err)
	}
	if resp.StatusCode != http.StatusOK || answer.Result.IsError {
		return fmt.Errorf("%s: %d %s", tool, resp.StatusCode, raw)
	}
	return json.Unmarshal(answer.Result.StructuredContent, out)
}

// TestStopAnswersAWaitingDecisionFullChain is the approval path end to end,
// over real TCP, across a restart (issue #3802): an agent asks, the request is
// notified, and the server is stopped while the agent waits. The wait is
// answered at once with the state that holds, pending, and no resolution; the
// stop is quick and no error. After the restart the agent waits again, bob
// decides, the agent gets that decision, and the audit has the chain once.
func TestStopAnswersAWaitingDecisionFullChain(t *testing.T) {
	var notified atomic.Int64
	ntfy := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		notified.Add(1)
	}))
	defer ntfy.Close()
	f := newStopFixture(t, ntfy.URL)

	// await starts a wait of 30 s and returns once the wait has polled.
	type waited struct {
		out schema.AwaitDecisionOutput
		err error
	}
	await := func(s *served, polled <-chan struct{}, id int64) <-chan waited {
		t.Helper()
		answer := make(chan waited, 1)
		go func() {
			var w waited
			w.err = f.agentTool(s.base, "await_decision", map[string]any{"approval_id": id, "timeout_ms": 30000}, &w.out)
			answer <- w
		}()
		select {
		case <-polled:
		case w := <-answer:
			t.Fatalf("the wait ended before it polled: %+v", w)
		case <-time.After(10 * time.Second):
			t.Fatal("await_decision never polled")
		}
		return answer
	}
	serve := func() (*served, <-chan struct{}) {
		t.Helper()
		polled := make(chan struct{})
		var once sync.Once
		return f.serve(t, func(s *Server) { s.awaitPolled = func() { once.Do(func() { close(polled) }) } }), polled
	}
	answerOf := func(answer <-chan waited) schema.AwaitDecisionOutput {
		t.Helper()
		select {
		case w := <-answer:
			if w.err != nil {
				t.Fatalf("the waiting agent got no answer: %v", w.err)
			}
			return w.out
		case <-time.After(15 * time.Second):
			t.Fatal("the waiting agent was never answered")
		}
		return schema.AwaitDecisionOutput{}
	}

	first, polled := serve()
	var asked schema.RequestApprovalOutput
	if err := f.agentTool(first.base, "request_approval", approvalMCPArguments(f.channel.ID, time.Now().Add(time.Hour)), &asked); err != nil {
		t.Fatal(err)
	}
	answer := await(first, polled, asked.ID)
	asOf := time.Now()
	first.stop()
	if got := answerOf(answer); got.State != schema.ApprovalStatePending || got.Resolution != nil {
		t.Errorf("the wait ended with state %q, resolution %+v; want pending and none", got.State, got.Resolution)
	}
	first.wantStopped(t, asOf, 2*time.Second)

	second, polled := serve()
	answer = await(second, polled, asked.ID)
	status, body := callWith(t, second.base, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", asked.ID), f.bobToken,
		fmt.Sprintf(`{"principal_id":%d,"option_id":"approve","reason":"fine"}`, f.bob.ID))
	if status != http.StatusOK {
		t.Fatalf("decide: %d %s", status, body)
	}
	if got := answerOf(answer); got.State != schema.ApprovalStateResolved || got.Resolution == nil || got.Resolution.Outcome != schema.OutcomeApproved {
		t.Errorf("after the restart the wait ended with %+v, want resolved and approved", got)
	}
	asOf = time.Now()
	second.stop()
	second.wantStopped(t, asOf, 2*time.Second)
	if got := notified.Load(); got != 2 {
		t.Errorf("notifications = %d, want 2: the request and its resolution", got)
	}

	st, err := store.Open(context.Background(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	events, err := st.ListAuditEvents(context.Background(), 0, 1000000)
	if err != nil {
		t.Fatal(err)
	}
	var chain []string
	for _, e := range events {
		if e.Subject == fmt.Sprintf("approval:%d", asked.ID) {
			chain = append(chain, e.Action)
		}
	}
	want := []string{store.AuditApprovalCreated, approvals.AuditNotifySent, store.AuditDecisionCast, store.AuditApprovalResolved, approvals.AuditNotifySent}
	if !equalStringSlices(chain, want) {
		t.Errorf("audit chain = %v, want %v", chain, want)
	}
}

// A stop waits for the requests in flight, and one that never ends is cut off
// at the end of that wait. Neither makes the stop an error (issue #3802).
func TestStopWithTransfersInFlight(t *testing.T) {
	const big = 32 << 20
	post := `{"body":"still here"}`
	tests := []struct {
		name string
		// request is what the client sends before the stop, and rest what it
		// sends after it.
		request func(f *stopFixture, file int64) string
		rest    string
		drain   time.Duration
		// answer is how what the client gets starts: nothing for a request
		// that was cut off before its answer.
		answer string
	}{
		{"an upload that never ends", func(f *stopFixture, _ int64) string {
			return "POST " + uploadPath("ops", "a.txt") + " HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + f.bobToken + "\r\nContent-Type: text/plain\r\nContent-Length: 1000\r\n\r\nhello"
		}, "", 300 * time.Millisecond, ""},
		{"a download nobody reads", func(f *stopFixture, file int64) string {
			return fmt.Sprintf("GET /v2/files/%d HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", file, f.bobToken)
		}, "", 300 * time.Millisecond, "HTTP/1.1 200"},
		{"a post that ends in time", func(f *stopFixture, _ int64) string {
			return fmt.Sprintf("POST /v1/channels/ops/messages HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", f.bobToken, len(post), post[:5])
		}, post[5:], 10 * time.Second, "HTTP/1.1 201"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newStopFixture(t, "")
			s := f.serve(t, func(s *Server) { s.drain = tt.drain })
			var file schema.FileV1
			req, err := http.NewRequest("POST", s.base+uploadPath("ops", "big.bin"), bytes.NewReader(make([]byte, big)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+f.bobToken)
			req.Header.Set("Content-Type", "application/octet-stream")
			resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err := json.Unmarshal(raw, &file); err != nil || resp.StatusCode != http.StatusCreated {
				t.Fatalf("upload: %d %s (%v)", resp.StatusCode, raw, err)
			}

			conn, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if _, err := io.WriteString(conn, tt.request(f, file.ID)); err != nil {
				t.Fatal(err)
			}
			// The request has to be the server's before the stop.
			time.Sleep(200 * time.Millisecond)
			asOf := time.Now()
			s.stop()
			if tt.rest != "" {
				time.Sleep(100 * time.Millisecond)
				if _, err := io.WriteString(conn, tt.rest); err != nil {
					t.Fatal(err)
				}
			}
			s.wantStopped(t, asOf, 3*time.Second)
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			got, _ := io.ReadAll(conn)
			if !strings.HasPrefix(string(got), tt.answer) || tt.answer == "" && len(got) != 0 {
				t.Errorf("the client got %.120q, want it to start with %q", got, tt.answer)
			}
			if len(got) >= big {
				t.Errorf("the download nobody read came whole: %d bytes", len(got))
			}
		})
	}
}
