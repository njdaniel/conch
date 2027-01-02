package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/push"
	"github.com/njdaniel/conch/internal/server/push/pushtest"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/server/translate/translatetest"
	"github.com/njdaniel/conch/pkg/schema"
)

// Several Servers in one process (issue #3279, ADR-024 Decision 5): each over
// its own store, each running its jobs with Run and served through httptest,
// with nothing shared by accident. Every pair is built the same way, so the
// two hold colliding ids: the same principal, channel and message ids.

// runServer runs srv.Run until the test ends, and fails the test if Run does
// not return nil promptly once its context ends. The returned stop ends it
// early; it is safe to call more than once.
func runServer(t *testing.T, srv *Server) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() { done <- srv.Run(ctx, func() { close(ready) }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("Run returned before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("Run never became ready")
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Run: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Error("Run did not return after its context ended")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// sameID fails unless the two servers' ids collide, which every case relies
// on: an id that differed could hide a lookup that crossed servers.
func sameID(t *testing.T, what string, a, b int64) {
	t.Helper()
	if a != b {
		t.Fatalf("%s: ids %d and %d differ; the fixture must give colliding ids", what, a, b)
	}
}

// readBody reads one message frame's body from conn.
func readBody(t *testing.T, conn *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var m struct {
		Body string `json:"body"`
	}
	if err := wsjson.Read(ctx, conn, &m); err != nil {
		t.Fatalf("read a message frame: %v", err)
	}
	return m.Body
}

// noFrame fails if conn delivers a frame within a short wait. The read's
// timeout closes the socket, so it is the last read of conn.
func noFrame(t *testing.T, conn *websocket.Conn, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, raw, err := conn.Read(ctx); err == nil {
		t.Errorf("%s: got a frame %s, want none", what, raw)
	}
}

func TestTwoServersOneProcess(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"message hubs", func(t *testing.T) {
			a, b := newMemberFixture(t), newMemberFixture(t)
			sameID(t, "general", a.general.ID, b.general.ID)
			sameID(t, "alice", a.alice.ID, b.alice.ID)
			baseA, baseB := wsTestServer(t, a.srv), wsTestServer(t, b.srv)
			runServer(t, a.srv)
			runServer(t, b.srv)
			ctx := context.Background()
			sa := dialAs(t, ctx, baseA, "/v2/ws?channel=general", a.rootTok)
			sb := dialAs(t, ctx, baseB, "/v2/ws?channel=general", b.rootTok)
			idA := a.postAs(t, a.aliceTok, "general", "only in A")
			idB := b.postAs(t, b.aliceTok, "general", "only in B")
			sameID(t, "message", idA, idB)
			if got := readBody(t, sa); got != "only in A" {
				t.Errorf("A's socket got %q first, want A's message", got)
			}
			if got := readBody(t, sb); got != "only in B" {
				t.Errorf("B's socket got %q first, want B's message (A's crossed over)", got)
			}
			noFrame(t, sa, "A's socket after its one message")
			noFrame(t, sb, "B's socket after its one message")
		}},
		{"events streams", func(t *testing.T) {
			a, b := newMemberFixture(t), newMemberFixture(t)
			sameID(t, "general", a.general.ID, b.general.ID)
			sameID(t, "root", a.root.ID, b.root.ID)
			runServer(t, a.srv)
			runServer(t, b.srv)
			subscribe := func(f *memberFixture) *eventsSub {
				sub := f.srv.events.subscribeKind(f.general.ID, f.root.ID, 0, true)
				t.Cleanup(sub.cancel)
				f.srv.events.mu.Lock()
				sub.memberships[f.general.ID] = struct{}{}
				f.srv.events.mu.Unlock()
				return sub
			}
			subA, subB := subscribe(a), subscribe(b)
			a.postAs(t, a.aliceTok, "general", "an event in A")
			owedMessage := func(sub *eventsSub) bool {
				_, _, _, refs, _ := sub.take()
				for _, r := range refs {
					if r.kind == eventMessage {
						return true
					}
				}
				return false
			}
			waitUntil(t, "A's events subscriber is owed A's message", func() bool { return owedMessage(subA) })
			if owedMessage(subB) {
				t.Error("B's events subscriber, same principal and channel ids, is owed A's message")
			}
		}},
		{"person streams, private-call hooks and sweeper", func(t *testing.T) {
			a, bobA, bobTokA, _ := privateCallHTTPFixture(t)
			b, bobB, bobTokB, _ := privateCallHTTPFixture(t)
			sameID(t, "bob", bobA.ID, bobB.ID)
			var nowA atomic.Int64
			nowA.Store(time.Now().UnixMilli())
			a.srv.now = func() time.Time { return time.UnixMilli(nowA.Load()) }
			runServer(t, a.srv)
			runServer(t, b.srv)
			pa := a.srv.person.subscribe(bobA.ID, 0, "a")
			pb := b.srv.person.subscribe(bobB.ID, 0, "b")
			t.Cleanup(pa.cancel)
			t.Cleanup(pb.cancel)
			queued := func(h *personHub, sub *personSub) int {
				h.mu.Lock()
				defer h.mu.Unlock()
				return len(sub.queue)
			}
			call := decodePrivateCallResponse(t, a.do(t, "POST", privateCallTestPair, a.aliceTok, `{"action_id":"only-in-a"}`), http.StatusCreated).Call
			waitUntil(t, "A's bob is sent A's call", func() bool { return queued(a.srv.person, pa) > 0 })
			if n := queued(b.srv.person, pb); n != 0 {
				t.Errorf("B's bob, same principal id, has %d frames queued from A's call", n)
			}
			history := func(f *authFixture, tok string) []schema.PrivateCallV1 {
				rec := f.do(t, "GET", privateCallTestPair, tok, "")
				if rec.Code != http.StatusOK {
					t.Fatalf("history = %d: %s", rec.Code, rec.Body)
				}
				var h schema.ListPrivateCallsResponseV1
				if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
					t.Fatal(err)
				}
				return h.Calls
			}
			// A's sweeper misses the call at its deadline; B has no call.
			nowA.Store(call.RingDeadline.Time().UnixMilli())
			waitUntil(t, "A's sweeper misses A's call", func() bool {
				calls := history(a, bobTokA)
				return len(calls) == 1 && calls[0].State == schema.PrivateCallStateMissed
			})
			if calls := history(b, bobTokB); len(calls) != 0 {
				t.Errorf("B's history, same conversation id, = %+v, want none", calls)
			}
		}},
		{"guest sweeper", func(t *testing.T) {
			a, b := newMemberFixture(t), newMemberFixture(t)
			gA := newGuest(t, a.srv, "", time.Hour, 300*time.Millisecond, a.general.ID)
			gB := newGuest(t, b.srv, "", time.Hour, time.Hour, b.general.ID)
			sameID(t, "guest", gA.Principal.ID, gB.Principal.ID)
			baseB := wsTestServer(t, b.srv)
			sockB := dialAs(t, context.Background(), baseB, "/v2/ws?channel=general", gB.Token)
			time.Sleep(400 * time.Millisecond)
			runServer(t, a.srv)
			runServer(t, b.srv)
			waitUntil(t, "A's sweeper ends A's guest", func() bool {
				v, err := a.srv.store.GuestVisitOf(context.Background(), gA.Principal.ID)
				return err == nil && v.State == schema.GuestStateEnded
			})
			if v, err := b.srv.store.GuestVisitOf(context.Background(), gB.Principal.ID); err != nil || v.State != schema.GuestStateActive {
				t.Errorf("B's guest, same principal id: %+v, %v; want active", v, err)
			}
			// The end in A dropped nothing in B: B's guest still receives.
			b.postAs(t, b.aliceTok, "general", "still here")
			if got := readBody(t, sockB); got != "still here" {
				t.Errorf("B's guest socket got %q, want B's message", got)
			}
		}},
		{"upload sweeper", func(t *testing.T) {
			a, b := newFileFixture(t), newFileFixture(t)
			fa := a.mustUpload(t, "ann", "a.bin", []byte("ONLY-A"))
			fb := b.mustUpload(t, "ann", "b.bin", []byte("ONLY-B"))
			sameID(t, "file", fa.ID, fb.ID)
			for _, f := range []*fileFixture{a, b} {
				f.srv.cfg.PendingUploadTTL = time.Hour
			}
			a.srv.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
			if n := blobCount(t, b.srv.cfg.DataDir); n != 1 {
				t.Fatalf("B's blobs before = %d, want 1", n)
			}
			runServer(t, a.srv)
			runServer(t, b.srv)
			waitUntil(t, "A's sweeper expires A's pending upload", func() bool { return blobCount(t, a.srv.cfg.DataDir) == 0 })
			if n := blobCount(t, b.srv.cfg.DataDir); n != 1 {
				t.Errorf("B's blobs = %d, want 1: A's sweep reached B", n)
			}
		}},
		{"push senders", func(t *testing.T) {
			a, b := newSendFixture(t, sendOpts{noStart: true}), newSendFixture(t, sendOpts{noStart: true})
			pa, pb := a.phone(t, "pat", "all"), b.phone(t, "pat", "all")
			sameID(t, "pat", pa.who.ID, pb.who.ID)
			if a.srv.pushSender == b.srv.pushSender {
				t.Fatal("the two servers share a push sender")
			}
			runServer(t, a.srv)
			runServer(t, b.srv)
			a.postAs(t, a.aliceTok, "general", "wake A")
			a.prov.WaitFor(t, 1, 5*time.Second)
			b.postAs(t, b.aliceTok, "general", "wake B")
			b.prov.WaitFor(t, 1, 5*time.Second)
			time.Sleep(200 * time.Millisecond)
			if n, m := a.prov.Count(), b.prov.Count(); n != 1 || m != 1 {
				t.Errorf("wakes = A %d, B %d; want one each", n, m)
			}
		}},
		{"WS tickets", func(t *testing.T) {
			a, b := newMemberFixture(t), newMemberFixture(t)
			baseA, baseB := wsTestServer(t, a.srv), wsTestServer(t, b.srv)
			runServer(t, a.srv)
			runServer(t, b.srv)
			ticket := func(f *memberFixture) string {
				rec := f.do(t, "POST", "/v1/ws-tickets", f.aliceTok, "")
				if rec.Code != http.StatusCreated {
					t.Fatalf("issue ticket = %d %s", rec.Code, rec.Body)
				}
				return decodeBody[schema.WSTicketV1](t, rec).Ticket
			}
			ctx := context.Background()
			refused := func(base, tk string) {
				t.Helper()
				conn, resp, err := openTicketSocket(ctx, base, "/v2/ws?channel=alpha&ticket="+tk)
				if err == nil {
					_ = conn.CloseNow()
					t.Fatal("another server's ticket opened a socket")
				}
				if resp == nil {
					t.Fatalf("no response: %v", err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusUnauthorized {
					t.Errorf("another server's ticket = %d, want 401", resp.StatusCode)
				}
			}
			tkA, tkB := ticket(a), ticket(b)
			refused(baseB, tkA)
			refused(baseA, tkB)
			// Each is still good where it was issued: the refusals spent nothing.
			for _, c := range []struct{ base, tk string }{{baseA, tkA}, {baseB, tkB}} {
				conn, _, err := openTicketSocket(ctx, c.base, "/v2/ws?channel=alpha&ticket="+c.tk) //nolint:bodyclose // upgraded
				if err != nil {
					t.Fatalf("own ticket: %v", err)
				}
				_ = conn.CloseNow()
			}
		}},
		{"rate limits", func(t *testing.T) {
			a, b := newEditWorld(t), newEditWorld(t)
			sameID(t, "message", a.wide, b.wide)
			for _, w := range []*editWorld{a, b} {
				w.srv.setMessageEditLimit(inviteLimit{name: "test", burst: 1, window: time.Hour})
			}
			runServer(t, a.srv)
			runServer(t, b.srv)
			if res := a.edit(t, "ann", "ops", a.wide, editBody("one")); res.status != http.StatusOK {
				t.Fatalf("A's first edit = %d %s", res.status, res.body)
			}
			if res := a.edit(t, "ann", "ops", a.wide, editBody("two")); res.status != http.StatusTooManyRequests {
				t.Fatalf("A's second edit = %d, want 429", res.status)
			}
			if res := b.edit(t, "ann", "ops", b.wide, editBody("one")); res.status != http.StatusOK {
				t.Errorf("B's first edit = %d %s; A's spent limit reached B", res.status, res.body)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, tc.run)
	}
}

// serverGoroutines counts the goroutines running or started by this
// package's code (the push package included), leaving out test goroutines.
// Idle HTTP connections of the test's fakes are net/http's and not counted.
func serverGoroutines() (int, string) {
	buf := make([]byte, 8<<20)
	n := runtime.Stack(buf, true)
	count := 0
	var ours []string
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.Contains(g, "conch/internal/server") && !strings.Contains(g, "testing.tRunner") {
			count++
			ours = append(ours, g)
		}
	}
	return count, strings.Join(ours, "\n\n")
}

// TestRunStopsEveryJob: Run starts every job Serve starts (voice poller,
// sweepers, translation, push sender) and returns only once each has
// stopped, leaving no goroutine of this package behind.
func TestRunStopsEveryJob(t *testing.T) {
	lk := newScriptedLiveKit(t)
	fake := translatetest.New()
	t.Cleanup(fake.Close)
	prov := pushtest.New(t)
	key, err := push.LoadOrCreateVAPIDKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServerWithConfig(t, Config{
		AuthMode:    AuthRequired,
		LiveKit:     voiceConfig(t, lk.URL),
		Translation: TranslationConfig{URL: fake.URL},
		Push:        PushConfig{WebPush: true, VAPID: key, AllowPrivate: true, Resolver: testPushHosts, client: prov.RoutedClient()},
	})
	jobs := []string{
		"(*voicePoller).",
		"startSessionSweeper",
		"startUploadSweeper",
		"startRoomPurger",
		"startGuestSweeper",
		"startPrivateCallSweeper",
		"startPendingLoginSweeper",
		"startTranslationSweeper",
		"push.(*Sender).Start",
	}
	// jobCounts is how many goroutines of this package match each job. An
	// earlier test's leftover could match a name, so each is compared with
	// its own count before Run, not with zero.
	jobCounts := func() map[string]int {
		_, stacks := serverGoroutines()
		counts := make(map[string]int, len(jobs))
		for _, g := range strings.Split(stacks, "\n\n") {
			for _, job := range jobs {
				if strings.Contains(g, job) {
					counts[job]++
				}
			}
		}
		return counts
	}
	before, _ := serverGoroutines()
	jobsBefore := jobCounts()
	stop := runServer(t, srv)
	// A job's goroutine may not have been scheduled yet when Ready runs, so
	// the stacks are read until each is there.
	missing := jobs
	for deadline := time.Now().Add(5 * time.Second); len(missing) > 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		_, running := serverGoroutines()
		missing = missing[:0:0]
		for _, job := range jobs {
			if !strings.Contains(running, job) {
				missing = append(missing, job)
			}
		}
	}
	for _, job := range missing {
		t.Errorf("Run did not start %s", job)
	}
	stop()
	for _, closed := range []struct {
		what string
		ok   bool
	}{{"message hub", srv.hub.Closed()}, {"events hub", srv.events.isClosed()}, {"person hub", srv.person.isClosed()}, {"voice sockets", srv.voice.isClosed()},
		{"telling of renames", srv.dmRenames.ctx.Err() != nil}} {
		if !closed.ok {
			t.Errorf("after Run: the %s is open", closed.what)
		}
	}
	// Every job's goroutines are gone, each by name, so one leaked job is
	// not hidden by an older goroutine exiting meanwhile; and the total is
	// back to where it was.
	deadline := time.Now().Add(2 * time.Second)
	for {
		after, stacks := serverGoroutines()
		counts := jobCounts()
		var left []string
		for _, job := range jobs {
			if counts[job] > jobsBefore[job] {
				left = append(left, fmt.Sprintf("%s (%d, %d before Run)", job, counts[job], jobsBefore[job]))
			}
		}
		if len(left) == 0 && after <= before {
			break
		}
		if len(left) > 0 && time.Now().After(deadline) {
			t.Fatalf("jobs still running after Run returned: %s\n%s", strings.Join(left, ", "), stacks)
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutines of this package after Run = %d, before = %d:\n%s", after, before, stacks)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunRefuses(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"a metrics address", Config{AuthMode: AuthRequired, MetricsListen: "127.0.0.1:0"}, "metrics"},
		{"relaxed invite limits", Config{AuthMode: AuthRequired, TestRelaxInviteLimits: true}, "loopback"},
		{"bad session thresholds", Config{AuthMode: AuthRequired, SessionStale: time.Minute, SessionOffline: time.Second}, "server:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServerWithConfig(t, tc.cfg)
			readied := false
			err := srv.Run(context.Background(), func() { readied = true })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Run = %v, want an error naming %q", err, tc.want)
			}
			if readied {
				t.Error("Ready was called for a start that failed")
			}
		})
	}
	t.Run("a second Run", func(t *testing.T) {
		srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
		runServer(t, srv)()
		if err := srv.Run(context.Background(), nil); err == nil {
			t.Fatal("a second Run on one Server succeeded")
		}
	})
	t.Run("Serve after Run", func(t *testing.T) {
		srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
		runServer(t, srv)()
		err := srv.Serve(context.Background())
		if err == nil || !strings.Contains(err.Error(), "already run") {
			t.Fatalf("Serve after Run = %v, want a refusal", err)
		}
		if srv.Addr() != "" {
			t.Error("a refused Serve bound a listener")
		}
	})
	t.Run("Run after Serve", func(t *testing.T) {
		srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
		// A Serve that has begun counts, even one whose start then fails:
		// a cancelled context ends this one before it binds.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = srv.Serve(ctx)
		if err := srv.Run(context.Background(), nil); err == nil {
			t.Fatal("Run after Serve succeeded")
		}
	})
}

// pastDueApproval stores an approval whose deadline has passed, with no
// timer armed: only a rehydrate arms one.
func pastDueApproval(t *testing.T, srv *Server) int64 {
	t.Helper()
	ctx := context.Background()
	ch, err := srv.store.CreateChannel(ctx, "deploys")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := srv.store.CreatePrincipal(ctx, store.PrincipalAgent, "deployer")
	if err != nil {
		t.Fatal(err)
	}
	a, err := srv.store.CreateApproval(ctx, store.ApprovalParams{
		RequesterID: agent.ID, ChannelID: ch.ID, Title: "Deploy", Body: "now",
		Options: []schema.Option{
			{ID: "approve", Label: "Approve", Kind: schema.OptionKindApprove},
			{ID: "reject", Label: "Reject", Kind: schema.OptionKindReject},
		},
		Deadline: time.Now().Add(200 * time.Millisecond), Quorum: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	return a.ID
}

func approvalState(t *testing.T, srv *Server, id int64) schema.ApprovalState {
	t.Helper()
	a, err := srv.store.ApprovalByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a.State
}

// TestServeUnchanged: Serve still binds, rehydrates the approvals manager,
// serves, and on shutdown closes every socket registry. Run, beside it,
// rehydrates its own manager before ready, as Serve does before it accepts
// (#3283), and closes it when it ends.
func TestServeUnchanged(t *testing.T) {
	t.Run("Serve", func(t *testing.T) {
		srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
		id := pastDueApproval(t, srv)
		if err := srv.Listen(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		served := make(chan error, 1)
		go func() { served <- srv.Serve(ctx) }()
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := httpGetWithRetry(t, client, "http://"+srv.Addr()+"/healthz")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("healthz = %d", resp.StatusCode)
		}
		waitUntil(t, "Serve's rehydrate arms the past-due approval", func() bool {
			return approvalState(t, srv, id) != schema.ApprovalStatePending
		})
		cancel()
		select {
		case err := <-served:
			if err != nil {
				t.Fatalf("Serve: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("Serve did not return")
		}
		if !srv.hub.Closed() || !srv.events.isClosed() || !srv.person.isClosed() || !srv.voice.isClosed() {
			t.Error("Serve returned with a socket registry open")
		}
	})
	t.Run("Run rehydrates approvals before ready", func(t *testing.T) {
		srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
		id := pastDueApproval(t, srv)
		before, err := srv.store.LastAuditID(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// Rehydrate writes this start's approvals_started row before it arms
		// a timer, so by ready the row is there.
		var startedAtReady bool
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		readied := make(chan struct{})
		go func() {
			done <- srv.Run(ctx, func() {
				e, err := srv.store.LastAuditEvent(context.Background(), approvals.AuditApprovalsStarted)
				startedAtReady = err == nil && e.ID > before
				close(readied)
			})
		}()
		<-readied
		if !startedAtReady {
			t.Error("Run called ready before it rehydrated the approvals")
		}
		waitUntil(t, "Run's rehydrate arms the past-due approval", func() bool {
			return approvalState(t, srv, id) != schema.ApprovalStatePending
		})
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
}

// TestHostServicesNilIsTodaysBudgets: with Config.Host nil every budget is
// built per server at today's capacity, and two servers share none of them.
func TestHostServicesNilIsTodaysBudgets(t *testing.T) {
	a := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
	b := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
	tests := []struct {
		name         string
		capA, capB   int
		want         int
		distinctFrom bool
	}{
		{"gzip workers", cap(a.gzWorkers), cap(b.gzWorkers), defaultGzipWorkers, a.gzWorkers != b.gzWorkers},
		{"large MCP slots", cap(a.mcpLargeSlots), cap(b.mcpLargeSlots), mcpLargeRequestSlots, a.mcpLargeSlots != b.mcpLargeSlots},
		{"avatar slots", cap(a.avatarSlots), cap(b.avatarSlots), avatarDecodeSlots, a.avatarSlots != b.avatarSlots},
		{"anonymous hash pool", cap(a.passwords.anonymous.slots), cap(b.passwords.anonymous.slots), hashPoolRunning, a.passwords != b.passwords},
		{"authenticated hash pool", cap(a.passwords.authenticated.slots), cap(b.passwords.authenticated.slots), hashPoolRunning, a.passwords.authenticated != b.passwords.authenticated},
		{"anonymous hash queue", a.passwords.anonymous.queued, b.passwords.anonymous.queued, hashPoolQueued, a.passwords.anonymous != b.passwords.anonymous},
		{"authenticated hash queue", a.passwords.authenticated.queued, b.passwords.authenticated.queued, hashPoolQueued, a.passwords.authenticated != b.passwords.authenticated},
		{"login limits", 0, 0, 0, a.logins != b.logins && a.logins.limits == loginLimitsFor(a.cfg)},
		{"invite and redeem limits", 0, 0, 0, a.inviteLimits != b.inviteLimits && a.inviteLimits.limits == defaultInviteLimits()},
		{"metrics registry", 0, 0, 0, a.metrics.reg != b.metrics.reg},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.capA != tc.want || tc.capB != tc.want {
				t.Errorf("capacity = %d and %d, want %d", tc.capA, tc.capB, tc.want)
			}
			if !tc.distinctFrom {
				t.Error("shared between two servers, or not today's value")
			}
		})
	}
}

// TestSocketCountersPerServer: a credential at the socket cap on one
// Server leaves the same credential id at zero on another.
func TestSocketCountersPerServer(t *testing.T) {
	a := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
	b := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
	const credential = 1
	for range maxSocketsPerCredential {
		if !a.sockets.acquire(credential) {
			t.Fatal("A refused a socket under the cap")
		}
	}
	if a.sockets.acquire(credential) {
		t.Fatal("A took a socket past the cap")
	}
	if n := b.sockets.count(credential); n != 0 {
		t.Errorf("B's count for the same credential id = %d, want 0", n)
	}
	if !b.sockets.acquire(credential) {
		t.Error("B refused the same credential id's first socket")
	}
}

// TestHostServicesShareGzipWorkers: a host's gzip pool is the one every
// Server over it uses; NewHostServices gives it today's capacity.
func TestHostServicesShareGzipWorkers(t *testing.T) {
	host := NewHostServices()
	a := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: host})
	b := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: host})
	if a.gzWorkers != host.gzWorkers || b.gzWorkers != host.gzWorkers {
		t.Error("a Server over the host does not use the host's gzip pool")
	}
	if c := cap(host.gzWorkers); c != defaultGzipWorkers {
		t.Errorf("host gzip capacity = %d, want %d", c, defaultGzipWorkers)
	}
}
