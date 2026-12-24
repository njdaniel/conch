package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// scriptedAdmission is a cell host's Admission as await_decision sees it
// (design 10-p2-cells.md §10.3.3, issue #3285): each Park gives the slot back,
// runs during (outside any slot, as another request would run meanwhile),
// runs the wait, and then comes back, or is refused on the way back when it
// is park number busyOn.
type scriptedAdmission struct {
	mu     sync.Mutex
	parks  int
	held   bool
	busyOn int
	during func(n int)
	// heldWhileWaiting counts waits that ran while the slot was held, which
	// must never happen.
	heldWhileWaiting int
}

func (a *scriptedAdmission) Park(ctx context.Context, wait func(context.Context) error) error {
	a.mu.Lock()
	a.parks++
	n := a.parks
	a.held = false
	a.mu.Unlock()
	if a.during != nil {
		a.during(n)
	}
	// Whether the slot is held is read at the moment the wait runs, not
	// after it. (The real slot's give-back is pinned through a real host in
	// internal/cellhost, TestAdmissionParkApprovalFullChain.)
	err := wait(func() context.Context {
		if a.slotHeld() {
			a.mu.Lock()
			a.heldWhileWaiting++
			a.mu.Unlock()
		}
		return ctx
	}())
	a.mu.Lock()
	defer a.mu.Unlock()
	if n == a.busyOn {
		return ErrParkBusy
	}
	a.held = true
	return err
}

// slotHeld is whether the request holds its slot now. A request starts
// holding it (the host admitted it); only Park gives it back.
func (a *scriptedAdmission) slotHeld() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.held
}

func (a *scriptedAdmission) FanOut(context.Context) (func(), bool) { return func() {}, true }

// admitted is a request the host has admitted: it holds its slot.
func admitted(a *scriptedAdmission) *scriptedAdmission {
	a.held = true
	return a
}

func (a *scriptedAdmission) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.parks
}

// mcpCallAdmitted is mcpCallInProcess for a request a cell host admitted:
// its context carries adm.
func mcpCallAdmitted[T any](t *testing.T, srv *Server, adm Admission, id int, name string, arguments map[string]any) T {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": name, "arguments": arguments}})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req = req.WithContext(WithAdmission(req.Context(), adm))
	req.Header.Set("Authorization", "Bearer token-1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("MCP %s status = %d, body = %s", name, rec.Code, rec.Body.String())
	}
	var response struct {
		Result struct {
			StructuredContent T    `json:"structuredContent"`
			IsError           bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode MCP %s response %s: %v", name, rec.Body.String(), err)
	}
	if response.Result.IsError {
		t.Fatalf("MCP %s returned tool error: %s", name, rec.Body.String())
	}
	return response.Result.StructuredContent
}

// TestMCPAwaitDecisionParkFullChain is the approval-path E2E of the Park
// change (CLAUDE.md rule 3; design 10-p2-cells.md §10.3.3; issue #3285): an
// agent requests an approval over MCP, ntfy is notified, the agent waits
// with await_decision under a cell host's admission, a human decides over
// REST, and the audit chain is whole.
//
// Under admission the wait gives its slot back between polls. When the way
// back is refused (ErrParkBusy), await_decision answers the last state it
// actually read, pending, with its effective timeout, and never a state it
// made up; a decision made while it was parked is seen by the next call.
func TestMCPAwaitDecisionParkFullChain(t *testing.T) {
	var delivered atomic.Int64
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		delivered.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ntfy.Close)
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthOff,
		Ntfy: approvals.NtfyConfig{Server: ntfy.URL, ApprovalsTopic: "approvals", UrgentTopic: "approvals-urgent"}})
	channel, agent, human := approvalTestFixture(t, srv)
	srv.cfg.MCPBearerTokens = map[string]int64{"token-1": agent.ID}

	// Request, under admission like every call of an admitted agent.
	created := mcpCallAdmitted[schema.RequestApprovalOutput](t, srv, admitted(&scriptedAdmission{}), 1, "request_approval",
		approvalMCPArguments(channel.ID, time.Now().Add(time.Hour)))

	// A wait that parks once and is refused its slot on the way back. The
	// human decides while it is parked, so the approval is resolved before
	// the wait returns; the wait must still answer what it read: pending.
	refused := admitted(&scriptedAdmission{busyOn: 1, during: func(n int) {
		if n == 1 {
			decideApprovalREST(t, srv, created.ID, human.ID)
		}
	}})
	started := time.Now()
	got := mcpCallAdmitted[schema.AwaitDecisionOutput](t, srv, refused, 2, "await_decision",
		map[string]any{"approval_id": created.ID, "timeout_ms": 5000})
	if got.State != schema.ApprovalStatePending || got.Resolution != nil || got.EffectiveTimeoutMS != 5000 {
		t.Fatalf("await refused on its way back = %+v, want the last state read: pending, no resolution, effective timeout 5000", got)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("await refused on its way back took %s; it answers at once, not at its timeout", elapsed)
	}
	if n := refused.count(); n != 1 {
		t.Errorf("parks = %d, want 1: the refused wait answers, it does not park again", n)
	}

	// The next call sees the decision made meanwhile, at its first read,
	// without parking.
	next := admitted(&scriptedAdmission{})
	resolved := mcpCallAdmitted[schema.AwaitDecisionOutput](t, srv, next, 3, "await_decision",
		map[string]any{"approval_id": created.ID, "timeout_ms": 5000})
	if resolved.State != schema.ApprovalStateResolved || resolved.Resolution == nil {
		t.Fatalf("the next await = %+v, want resolved with its resolution", resolved)
	}
	if n := next.count(); n != 0 {
		t.Errorf("parks of an await on a terminal approval = %d, want 0", n)
	}
	checked := mcpCallAdmitted[schema.CheckDecisionOutput](t, srv, next, 4, "check_decision", map[string]any{"approval_id": created.ID})
	if !reflect.DeepEqual(resolved.Resolution, checked.Resolution) {
		t.Fatalf("await/check resolutions differ: await=%+v check=%+v", resolved.Resolution, checked.Resolution)
	}
	for _, a := range []*scriptedAdmission{refused, next} {
		if a.heldWhileWaiting != 0 {
			t.Errorf("a wait ran holding its slot %d times", a.heldWhileWaiting)
		}
	}

	events, err := srv.store.ListAuditEvents(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, event := range events {
		if event.Subject == fmt.Sprintf("approval:%d", created.ID) {
			actions = append(actions, event.Action)
		}
	}
	want := []string{store.AuditApprovalCreated, approvals.AuditNotifySent, store.AuditDecisionCast, store.AuditApprovalResolved, approvals.AuditNotifySent}
	if !reflect.DeepEqual(actions, want) {
		t.Fatalf("audit chain = %v, want %v", actions, want)
	}
	if got := delivered.Load(); got != 2 {
		t.Errorf("notifications that reached ntfy = %d, want 2 (created, resolved)", got)
	}
}

// TestMCPAwaitDecisionParksBetweenPolls: a wait that is not refused parks at
// every poll, holding no slot while it waits, and returns the decision once
// the human makes it; with no admission (single mode) nothing parks at all.
func TestMCPAwaitDecisionParksBetweenPolls(t *testing.T) {
	tests := []struct {
		name      string
		admission bool
	}{
		{"under a cell host", true},
		{"single mode", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			channel, agent, human := approvalTestFixture(t, srv)
			srv.cfg.MCPBearerTokens = map[string]int64{"token-1": agent.ID}
			created := mcpCallInProcess[schema.RequestApprovalOutput](t, srv, 1, "request_approval",
				approvalMCPArguments(channel.ID, time.Now().Add(time.Hour)))
			var decided sync.Once
			decide := func() { decided.Do(func() { decideApprovalREST(t, srv, created.ID, human.ID) }) }
			var got schema.AwaitDecisionOutput
			args := map[string]any{"approval_id": created.ID, "timeout_ms": 10000}
			if tt.admission {
				adm := admitted(&scriptedAdmission{during: func(n int) {
					if n == 2 {
						decide()
					}
				}})
				got = mcpCallAdmitted[schema.AwaitDecisionOutput](t, srv, adm, 2, "await_decision", args)
				if n := adm.count(); n < 2 {
					t.Errorf("parks = %d, want at least 2 (one per poll)", n)
				}
				if adm.heldWhileWaiting != 0 {
					t.Errorf("a wait ran holding its slot %d times", adm.heldWhileWaiting)
				}
			} else {
				srv.awaitPolled = decide
				got = mcpCallInProcess[schema.AwaitDecisionOutput](t, srv, 2, "await_decision", args)
			}
			if got.State != schema.ApprovalStateResolved || got.Resolution == nil {
				t.Fatalf("await = %+v, want resolved", got)
			}
		})
	}
}
