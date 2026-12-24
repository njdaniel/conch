package cellhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// addCredential gives principal id of the cell in dir another credential,
// before the host opens it.
func addCredential(t *testing.T, dir string, id int64, label string) string {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	_, tok, err := st.CreateCredential(context.Background(), "system", id, label, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// deadPeer opens a WebSocket on path by hand and then never reads or
// writes again: a peer that will never answer a close.
func deadPeer(t *testing.T, h *testHost, path, token string) net.Conn {
	t.Helper()
	u, err := url.Parse(h.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	req := "GET " + path + " HTTP/1.1\r\nHost: " + u.Host +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13" +
		"\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer " + token + "\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("dead peer's handshake: %d", resp.StatusCode)
	}
	return conn
}

// TestAdmissionCloseNeverHoldsTheFanOutToken: a socket whose peer never
// answers the close handshake gives its cell's fan-out token back before it
// closes, so its cell's other subscribers keep getting frames while the close
// waits (security review of #3285). The cell has one token, as on the
// droplet.
func TestAdmissionCloseNeverHoldsTheFanOutToken(t *testing.T) {
	w := newWorld(t)
	deadTok := addCredential(t, w[0].dir, 1, "dead-peer")
	h := runHostWith(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)},
		Options{Admission: AdmissionOptions{InFlight: 8}}, hooks{}, func(h *Host) {
			h.admission.byID[idOf("alpha")].fan = make(chan struct{}, 1)
		})
	deadPeer(t, h, "/c/alpha/v2/ws?channel=general", deadTok)
	live := dialCell(t, h, "/c/alpha/v2/ws?channel=general", w[0].token)

	// Revoking the dead peer's credential drops its subscription: its
	// socket takes the token for that frame, then closes, and the close
	// waits on a peer that will never answer.
	if got := h.call(t, "DELETE", "/c/alpha/v1/credentials/current", deadTok, nil); got.status >= 300 {
		t.Fatalf("revoke: %d %s", got.status, got.body)
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if got := h.call(t, "POST", "/c/alpha/v1/channels/general/messages", w[0].token,
		strings.NewReader(`{"body":"after the dead peer"}`)); got.status != http.StatusCreated {
		t.Fatalf("post: %d %s", got.status, got.body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		_, raw, err := live.Read(ctx)
		if err != nil {
			t.Fatalf("the live subscriber got nothing for %s while the dead peer's close waited: %v", time.Since(start), err)
		}
		if strings.Contains(string(raw), "after the dead peer") {
			break
		}
	}
	waitFor(t, "alpha's token to be free", func() bool { return len(h.admission.byID[idOf("alpha")].fan) == 0 })
}

// mcpCall calls one MCP tool on a cell through the host's listener.
func mcpCall[T any](t *testing.T, h *testHost, slug, token string, id int, name string, args map[string]any) T {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", h.url+"/c/"+slug+"/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Errorf("MCP %s: %v", name, err)
		var zero T
		return zero
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		Result struct {
			StructuredContent T    `json:"structuredContent"`
			IsError           bool `json:"isError"`
		} `json:"result"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &out) != nil || out.Result.IsError {
		t.Errorf("MCP %s: %d %s", name, resp.StatusCode, raw)
	}
	return out.Result.StructuredContent
}

// TestAdmissionParkApprovalFullChain is the approval-path E2E of Park through
// a real two-cell host with admission on (CLAUDE.md rule 3; design
// 10-p2-cells.md §10.3.3): an agent in alpha requests an approval over MCP,
// ntfy is notified, the agent waits with await_decision, which holds no slot
// while it is parked; the operator decides over REST meanwhile; the wait
// comes back for a slot and answers the resolution; the audit chain is whole.
func TestAdmissionParkApprovalFullChain(t *testing.T) {
	var delivered atomic.Int64
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		delivered.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ntfy.Close)

	w := newWorld(t)
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(w[0].dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.CreatePrincipal(ctx, store.PrincipalAgent, "robo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddChannelMember(ctx, "system", 1, agent.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.PutAgentManifest(ctx, "system", agent.ID, schema.PutAgentManifestRequestV1{
		DisplayName: "robo", Tier: schema.AgentTierC, Capabilities: schema.Capabilities(),
		Channels: []schema.ChannelGrant{{ChannelID: 1, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAgentSponsor(ctx, "system", 0, agent.ID, 1); err != nil {
		t.Fatal(err)
	}
	_, agentTok, err := st.CreateCredential(ctx, "system", agent.ID, "mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	alpha := specOf(w[0].slug, w[0].dir)
	alpha.Config.Ntfy = approvals.NtfyConfig{Server: ntfy.URL, ApprovalsTopic: "approvals", UrgentTopic: "approvals-urgent"}
	h := runHost(t, []CellSpec{alpha, specOf(w[1].slug, w[1].dir)}, Options{Admission: AdmissionOptions{InFlight: 4}})

	created := mcpCall[schema.RequestApprovalOutput](t, h, "alpha", agentTok, 1, "request_approval", map[string]any{
		"channel_id": 1, "title": "Deploy", "body": "approve to deploy",
		"options":  []map[string]any{{"id": "approve", "kind": "approve", "label": "Approve"}, {"id": "reject", "kind": "reject", "label": "Reject"}},
		"deadline": time.Now().Add(time.Hour).Format(time.RFC3339Nano), "quorum": 1,
	})
	if created.ID == 0 {
		t.Fatal("request_approval created nothing")
	}
	awaited := make(chan schema.AwaitDecisionOutput, 1)
	go func() {
		awaited <- mcpCall[schema.AwaitDecisionOutput](t, h, "alpha", agentTok, 2, "await_decision",
			map[string]any{"approval_id": created.ID, "timeout_ms": 20000})
	}()
	// Several polls in: the wait has started and parked, so it holds no
	// slot. The sleep makes sure it started; under load it can still be on
	// its way to parking, so wait for its slot to come back: a wait that
	// never parked would hold it until the timeout and fail here.
	time.Sleep(700 * time.Millisecond)
	select {
	case got := <-awaited:
		t.Fatalf("await returned before any decision: %+v", got)
	default:
	}
	waitFor(t, "a parked await_decision holds no slot", func() bool { return heldOf(h.Host) == 0 })
	if got := h.call(t, "POST", fmt.Sprintf("/c/alpha/v1/approvals/%d/decisions", created.ID), w[0].token,
		strings.NewReader(`{"option_id":"approve","reason":"fine"}`)); got.status != http.StatusOK {
		t.Fatalf("decide: %d %s", got.status, got.body)
	}
	var got schema.AwaitDecisionOutput
	select {
	case got = <-awaited:
	case <-time.After(10 * time.Second):
		t.Fatal("await_decision did not come back after the decision")
	}
	if got.State != schema.ApprovalStateResolved || got.Resolution == nil {
		t.Fatalf("await = %+v, want resolved with its resolution", got)
	}
	h.stop()

	st, err = store.Open(ctx, filepath.Join(w[0].dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	events, err := st.ListAuditEvents(ctx, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range events {
		if e.Subject == fmt.Sprintf("approval:%d", created.ID) {
			actions = append(actions, e.Action)
		}
	}
	want := []string{store.AuditApprovalCreated, approvals.AuditNotifySent, store.AuditDecisionCast, store.AuditApprovalResolved, approvals.AuditNotifySent}
	if !reflect.DeepEqual(actions, want) {
		t.Errorf("audit chain = %v, want %v", actions, want)
	}
	if n := delivered.Load(); n != 2 {
		t.Errorf("notifications delivered = %d, want 2", n)
	}
}
