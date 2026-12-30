package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestApprovalChainWhileWritersPost is the approval path end to end, over
// real TCP, on a busy server (issue #3629): four people post without a pause
// while approvals go through request, notify, resolve and audit. The store's
// writers stand in line, so each step gets its turn after at most the few
// writes that were there before it, and nobody is refused. Before, a step
// could lose the lock to the posters for 5 s and answer 500.
func TestApprovalChainWhileWritersPost(t *testing.T) {
	const posters, chains = 4, 5
	ctx := context.Background()
	var notified atomic.Int64
	ntfy := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		notified.Add(1)
	}))
	defer ntfy.Close()

	path := filepath.Join(t.TempDir(), "conch.db")
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	srv := New(Config{AuthMode: AuthRequired, DataDir: t.TempDir(), Listen: "127.0.0.1:0", Version: "test",
		Ntfy: approvals.NtfyConfig{Server: ntfy.URL, ApprovalsTopic: "approvals", UrgentTopic: "urgent", Timeout: 5 * time.Second}}, st)
	if _, _, _, err := st.BootstrapOperator(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	channel, err := st.CreateChannel(ctx, "ops")
	if err != nil {
		t.Fatal(err)
	}
	member := func(name string) (store.Principal, string) {
		t.Helper()
		p, err := st.CreatePrincipal(ctx, store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := st.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddChannelMember(ctx, "system", channel.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		return p, tok
	}
	ann, annTok := member("ann")
	bob, bobTok := member("bob")

	web := httptest.NewServer(srv.Handler())
	defer web.Close()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	halt := sync.OnceFunc(func() { close(stop); wg.Wait() })
	defer halt()
	var posted atomic.Int64
	for i := range posters {
		_, tok := member(fmt.Sprintf("poster-%d", i))
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if status, body := callWith(t, web.URL, "POST", "/v1/channels/ops/messages", tok, `{"body":"busy"}`); status != http.StatusCreated {
					t.Errorf("post: %d %s", status, body)
					return
				}
				posted.Add(1)
			}
		})
	}

	var ids []int64
	for i := range chains {
		status, body := callWith(t, web.URL, "POST", "/v1/approvals", annTok, createApprovalBody(channel.ID, ann.ID))
		if status != http.StatusCreated {
			t.Fatalf("request %d: %d %s", i, status, body)
		}
		var created schema.CreateApprovalResponseV1
		if err := json.Unmarshal([]byte(body), &created); err != nil {
			t.Fatal(err)
		}
		status, body = callWith(t, web.URL, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", created.Approval.ID), bobTok,
			fmt.Sprintf(`{"principal_id":%d,"option_id":"approve","reason":"fine"}`, bob.ID))
		if status != http.StatusOK {
			t.Fatalf("resolve %d: %d %s", i, status, body)
		}
		var decided schema.CastDecisionResponseV1
		if err := json.Unmarshal([]byte(body), &decided); err != nil {
			t.Fatal(err)
		}
		if decided.State != schema.ApprovalStateResolved || decided.Resolution == nil || decided.Resolution.Outcome != schema.OutcomeApproved {
			t.Fatalf("decision %d = %+v, want resolved and approved", i, decided)
		}
		ids = append(ids, created.Approval.ID)
	}
	halt()
	if posted.Load() < chains {
		t.Errorf("only %d posts went through: the server was not busy", posted.Load())
	}
	if got := notified.Load(); got != 2*chains {
		t.Errorf("notifications = %d, want %d: the created and the resolved one of each approval", got, 2*chains)
	}

	// What a restart would find: read through a second handle on the file.
	web.Close()
	other, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	events, err := other.ListAuditEvents(ctx, 0, 1000000)
	if err != nil {
		t.Fatal(err)
	}
	chain := map[string][]string{}
	for _, e := range events {
		chain[e.Subject] = append(chain[e.Subject], e.Action)
	}
	want := []string{store.AuditApprovalCreated, approvals.AuditNotifySent, store.AuditDecisionCast, store.AuditApprovalResolved, approvals.AuditNotifySent}
	for _, id := range ids {
		if got := chain[fmt.Sprintf("approval:%d", id)]; !equalStringSlices(got, want) {
			t.Errorf("durable audit chain of approval %d = %v, want %v", id, got, want)
		}
	}
	t.Logf("%d approvals resolved among %d posts", chains, posted.Load())
}
