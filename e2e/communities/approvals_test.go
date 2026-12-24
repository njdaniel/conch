// Package communities is the multi-community P2 end-to-end suite: several
// communities' servers in one cell host (internal/cellhost), driven only
// through the host's handler, as a client would (docs/design/multi-community/
// 10-p2-cells.md). This file is the approval chain of issue #3283 (CLAUDE.md
// rule 3); #3289 builds the rest of the suite around it.
package communities

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/cellhost"
	"github.com/njdaniel/conch/internal/mcpclient"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// community is one cell of the colliding world: principal 1 is its owner,
// principal 2 its agent, channel 1 its general, in alpha and in bravo alike.
type community struct {
	slug       string
	owner      string
	dir        string
	ownerToken string
	agentToken string
	general    int64
}

// newCommunity seeds a cell directory: an owner, general, and an agent
// seated in general that may request, await and check approvals there,
// sponsored by the owner.
func newCommunity(t *testing.T, slug, owner string) community {
	t.Helper()
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), slug)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	op, _, ownerTok, err := st.BootstrapOperator(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := st.CreateChannel(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.CreatePrincipal(ctx, store.PrincipalAgent, slug+"-deployer")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{op.ID, agent.ID} {
		if _, err := st.AddChannelMember(ctx, "system", ch.ID, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.PutAgentManifest(ctx, "system", agent.ID, schema.PutAgentManifestRequestV1{
		DisplayName: slug + " deployer", Tier: schema.AgentTierC,
		Capabilities: []schema.Capability{schema.CapabilityApprovalsRequest, schema.CapabilityApprovalsAwait, schema.CapabilityApprovalsCheck},
		Channels:     []schema.ChannelGrant{{ChannelID: ch.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAgentSponsor(ctx, "system", 0, agent.ID, op.ID); err != nil {
		t.Fatal(err)
	}
	_, agentTok, err := st.CreateCredential(ctx, "system", agent.ID, "e2e", nil)
	if err != nil {
		t.Fatal(err)
	}
	if op.ID != 1 || agent.ID != 2 || ch.ID != 1 {
		t.Fatalf("%s: owner %d, agent %d, general %d; the world needs colliding ids", slug, op.ID, agent.ID, ch.ID)
	}
	return community{slug: slug, owner: owner, dir: dir, ownerToken: ownerTok, agentToken: agentTok, general: ch.ID}
}

// ntfyServer is a fake ntfy that records every topic posted to.
type ntfyServer struct {
	*httptest.Server
	mu    sync.Mutex
	posts []string
}

func newNtfy(t *testing.T) *ntfyServer {
	t.Helper()
	n := &ntfyServer{}
	n.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		n.posts = append(n.posts, r.URL.Path)
		n.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(n.Close)
	return n
}

// topics is how many posts each topic got.
func (n *ntfyServer) topics() map[string]int {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]int{}
	for _, p := range n.posts {
		out[p]++
	}
	return out
}

// spec is c's cell, notifying on <slug>-approvals and <slug>-urgent.
func (c community) spec(ntfy *ntfyServer) cellhost.CellSpec {
	return cellhost.CellSpec{ID: cellIDOf(c.slug), Slug: c.slug, Dir: c.dir, Config: server.Config{
		AuthMode: server.AuthRequired, Version: "communities-e2e",
		Ntfy: approvals.NtfyConfig{Server: ntfy.URL, ApprovalsTopic: c.slug + "-approvals", UrgentTopic: c.slug + "-urgent", Timeout: 2 * time.Second},
	}}
}

// host is a running cell host on a loopback listener.
type host struct {
	*cellhost.Host
	url  string
	stop func()
}

// runHost runs a host over specs until stop (or the test's end), and waits
// until every cell is active.
func runHost(t *testing.T, specs []cellhost.CellSpec) *host {
	t.Helper()
	h, err := cellhost.New(specs, cellhost.Options{StopTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	srv := httptest.NewServer(h.Handler())
	var once sync.Once
	stop := func() {
		once.Do(func() {
			srv.Close()
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Run: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	waitFor(t, "every cell is active", func() bool {
		for _, s := range h.Status() {
			if s.State != cellhost.StateActive {
				return false
			}
		}
		return true
	})
	return &host{Host: h, url: srv.URL, stop: stop}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// do sends one request to the host and returns its status and body.
func (h *host) do(t *testing.T, method, path, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, h.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// request has c's agent raise an approval over MCP, through /c/<slug>/mcp.
func (h *host) request(t *testing.T, c community, title string, deadline time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	agent := mcpclient.New(h.url+"/c/"+c.slug, c.agentToken)
	if err := agent.Initialize(ctx, "communities-e2e"); err != nil {
		t.Fatalf("%s agent initialize: %v", c.slug, err)
	}
	out, err := agent.RequestApproval(ctx, schema.CreateApprovalRequestV1{
		RequesterID: 2, ChannelID: c.general, Title: title, Body: "ship it",
		Options: []schema.Option{
			{ID: "approve", Label: "Approve", Kind: schema.OptionKindApprove},
			{ID: "reject", Label: "Reject", Kind: schema.OptionKindReject},
		},
		Deadline: schema.NewTimestamp(deadline), Quorum: 1,
	})
	if err != nil {
		t.Fatalf("%s request_approval: %v", c.slug, err)
	}
	return out.ID
}

// decide resolves approval id in c as token's holder, and returns the status.
func (h *host) decide(t *testing.T, c community, token string, id int64) (int, string) {
	t.Helper()
	return h.do(t, "POST", fmt.Sprintf("/c/%s/v1/approvals/%d/decisions", c.slug, id), token, `{"option_id":"approve","reason":"looks right"}`)
}

// state is approval id's state in c, read as c's owner.
func (h *host) state(t *testing.T, c community, id int64) schema.ApprovalState {
	t.Helper()
	code, body := h.do(t, "GET", fmt.Sprintf("/c/%s/v1/approvals/%d", c.slug, id), c.ownerToken, "")
	if code != http.StatusOK {
		t.Fatalf("%s approval %d = %d %s", c.slug, id, code, body)
	}
	var resp schema.GetApprovalResponseV1
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Approval.State
}

// chain is c's audit trail of approval id, from its owner's export: each
// row's action, and a notify row's event.
func (h *host) chain(t *testing.T, c community, id int64) []string {
	t.Helper()
	code, body := h.do(t, "GET", "/c/"+c.slug+"/v1/audit", c.ownerToken, "")
	if code != http.StatusOK {
		t.Fatalf("%s audit = %d %s", c.slug, code, body)
	}
	subject := fmt.Sprintf("approval:%d", id)
	var rows []string
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var e schema.AuditEventV1
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("audit line %s: %v", sc.Bytes(), err)
		}
		if e.Subject != subject {
			continue
		}
		switch e.Action {
		case approvals.AuditNotifySent, approvals.AuditNotifyFailed:
			event, _, _ := strings.Cut(e.Detail, " ")
			rows = append(rows, e.Action+" "+event)
		default:
			rows = append(rows, e.Action)
		}
	}
	return rows
}

func sent(event string) string { return approvals.AuditNotifySent + " event=" + event }

// The chains a resolved approval leaves.
var (
	requestedChain = []string{store.AuditApprovalCreated, sent("created")}
	resolvedChain  = []string{store.AuditApprovalCreated, sent("created"), store.AuditDecisionCast, store.AuditApprovalResolved, sent("resolved")}
)

// TestApprovalChainAcrossCommunities is the CLAUDE.md rule 3 chain, request
// → notify → resolve → audit, in two communities of one host whose ids
// collide: each community's agent raises approval 1, on its own topic; its
// own owner resolves it, while the other community's owner credential is
// refused at it (I-14, P2 form); each audit log holds its own chain and none
// of the other's. Then the host restarts with approval 2 pending in each,
// and each is rehydrated and escalates at its own deadline, on its own
// urgent topic.
func TestApprovalChainAcrossCommunities(t *testing.T) {
	alpha, bravo := newCommunity(t, "alpha", "ann"), newCommunity(t, "bravo", "ben")
	ntfy := newNtfy(t)
	specs := []cellhost.CellSpec{alpha.spec(ntfy), bravo.spec(ntfy)}
	h := runHost(t, specs)

	for _, tc := range []struct {
		c, other community
		before   map[string]int // ntfy posts before this community's turn
	}{
		{c: alpha, other: bravo, before: map[string]int{}},
		{c: bravo, other: alpha, before: map[string]int{"/alpha-approvals": 2}},
	} {
		c, other := tc.c, tc.other
		// Request, over MCP, in c: approval 1, as in the other community.
		if id := h.request(t, c, c.slug+" deploy", time.Now().Add(time.Hour)); id != 1 {
			t.Fatalf("%s's first approval is %d; the world needs colliding id 1", c.slug, id)
		}
		// Notify: on c's approvals topic, and nowhere else.
		want := union(tc.before, map[string]int{"/" + c.slug + "-approvals": 1})
		waitFor(t, c.slug+"'s request is notified", func() bool { return maps.Equal(ntfy.topics(), want) })
		if got := h.chain(t, c, 1); !slices.Equal(got, requestedChain) {
			t.Fatalf("%s's chain after the request = %q, want %q", c.slug, got, requestedChain)
		}

		// I-14: the other community's owner credential means nothing here.
		if code, body := h.decide(t, c, other.ownerToken, 1); code != http.StatusUnauthorized {
			t.Errorf("%s's owner deciding %s's approval 1 = %d %s, want 401", other.slug, c.slug, code, body)
		}
		if s := h.state(t, c, 1); s != schema.ApprovalStatePending {
			t.Errorf("%s's approval 1 after the other owner's attempt is %s, want pending", c.slug, s)
		}
		if got := h.chain(t, c, 1); !slices.Equal(got, requestedChain) {
			t.Errorf("%s's chain after the other owner's attempt = %q, want %q", c.slug, got, requestedChain)
		}

		// Resolve, as c's own owner.
		if code, body := h.decide(t, c, c.ownerToken, 1); code != http.StatusOK {
			t.Fatalf("%s's owner deciding = %d %s", c.slug, code, body)
		}
		want = union(tc.before, map[string]int{"/" + c.slug + "-approvals": 2})
		waitFor(t, c.slug+"'s resolution is notified", func() bool { return maps.Equal(ntfy.topics(), want) })

		// Audit: c's full chain, in order; the other community's approval
		// 1 has none of c's rows.
		waitFor(t, c.slug+"'s chain is complete", func() bool { return slices.Equal(h.chain(t, c, 1), resolvedChain) })
		otherWant := createdOrNone(other == alpha, resolvedChain)
		if got := h.chain(t, other, 1); !slices.Equal(got, otherWant) {
			t.Errorf("%s's chain of approval 1 = %q, want %q", other.slug, got, otherWant)
		}
	}

	// Across a host restart: approval 2 pending in each, with deadlines a
	// second and a half apart.
	alphaDue := time.Now().Add(3 * time.Second)
	bravoDue := alphaDue.Add(1500 * time.Millisecond)
	if id := h.request(t, alpha, "alpha restart", alphaDue); id != 2 {
		t.Fatalf("alpha's second approval is %d", id)
	}
	if id := h.request(t, bravo, "bravo restart", bravoDue); id != 2 {
		t.Fatalf("bravo's second approval is %d", id)
	}
	h.stop()
	h = runHost(t, specs)
	if time.Now().After(alphaDue) {
		t.Fatal("the restart took longer than alpha's deadline leaves; the test proves nothing")
	}

	escalated := []string{store.AuditApprovalCreated, sent("created"), store.AuditApprovalEscalated, sent("escalated")}
	waitFor(t, "alpha's approval 2 escalates after the restart", func() bool { return slices.Equal(h.chain(t, alpha, 2), escalated) })
	if time.Now().Before(alphaDue) {
		t.Error("alpha's approval 2 escalated before its deadline")
	}
	if time.Now().Before(bravoDue) {
		if s := h.state(t, bravo, 2); s != schema.ApprovalStatePending {
			t.Errorf("bravo's approval 2 is %s at alpha's deadline, want pending until its own", s)
		}
	}
	waitFor(t, "bravo's approval 2 escalates at its own deadline", func() bool { return slices.Equal(h.chain(t, bravo, 2), escalated) })
	if time.Now().Before(bravoDue) {
		t.Error("bravo's approval 2 escalated before its deadline")
	}
	// Resolve both: the chain completes in each, on its own topics.
	for _, c := range []community{alpha, bravo} {
		if code, body := h.decide(t, c, c.ownerToken, 2); code != http.StatusOK {
			t.Fatalf("%s's owner deciding approval 2 = %d %s", c.slug, code, body)
		}
	}
	want := map[string]int{"/alpha-approvals": 4, "/alpha-urgent": 1, "/bravo-approvals": 4, "/bravo-urgent": 1}
	waitFor(t, "every notification of approval 2", func() bool { return maps.Equal(ntfy.topics(), want) })
	full := []string{store.AuditApprovalCreated, sent("created"), store.AuditApprovalEscalated, sent("escalated"),
		store.AuditDecisionCast, store.AuditApprovalResolved, sent("resolved")}
	for _, c := range []community{alpha, bravo} {
		waitFor(t, c.slug+"'s chain of approval 2 is complete", func() bool { return slices.Equal(h.chain(t, c, 2), full) })
		if got := h.chain(t, c, 1); !slices.Equal(got, resolvedChain) {
			t.Errorf("%s's chain of approval 1 after the restart = %q, want %q", c.slug, got, resolvedChain)
		}
	}
}

// createdOrNone is what the other community's approval 1 shows while it is
// the first community's turn: nothing yet when the other is bravo (its turn
// comes second), or its own resolved chain when it is alpha.
func createdOrNone(otherIsAlpha bool, resolved []string) []string {
	if otherIsAlpha {
		return resolved
	}
	return nil
}

// union is a and b, b's counts winning.
func union(a, b map[string]int) map[string]int {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}

// cellIDOf is the opaque id this test gives the cell of slug: stable for it,
// and never containing it, since the host refuses an id that holds the slug
// (issue #3287).
func cellIDOf(slug string) cellhost.CellID {
	sum := sha256.Sum256([]byte(slug))
	return cellhost.CellID("c-" + hex.EncodeToString(sum[:4]))
}
