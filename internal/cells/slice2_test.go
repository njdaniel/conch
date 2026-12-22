package cells

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestLockOrderRule: a cell transaction may read instance.db; an instance
// transaction never calls into a cell; a cell transaction never writes
// instance.db.
func TestLockOrderRule(t *testing.T) {
	f := newFixture(t)
	f.use(f.annTok, "alpha")
	tests := []struct {
		name string
		run  func(ctx context.Context) error
		want error
	}{
		{"cell read inside an instance transaction", func(ctx context.Context) error {
			return f.inst.tx(ctx, func(ctx context.Context, _ *sql.Tx) error {
				_, _, err := f.alpha.ShadowFor(ctx, f.annCred.ID)
				return err
			})
		}, ErrLockOrder},
		{"cell write inside an instance transaction", func(ctx context.Context) error {
			return f.inst.tx(ctx, func(ctx context.Context, _ *sql.Tx) error {
				return f.alpha.SetLinkRef(ctx, f.annA, []byte("x"))
			})
		}, ErrLockOrder},
		{"cell transaction inside an instance transaction", func(ctx context.Context) error {
			return f.inst.tx(ctx, func(ctx context.Context, _ *sql.Tx) error {
				return f.alpha.tx(ctx, func(context.Context, *sql.Tx) error { return nil })
			})
		}, ErrLockOrder},
		{"instance write inside a cell transaction", func(ctx context.Context) error {
			return f.alpha.tx(ctx, func(ctx context.Context, _ *sql.Tx) error {
				return f.inst.RecordShadowRevocation(ctx, f.annCred.ID, f.alpha.ID)
			})
		}, ErrLockOrder},
		{"instance transaction inside a cell transaction", func(ctx context.Context) error {
			return f.alpha.tx(ctx, func(ctx context.Context, _ *sql.Tx) error {
				return f.inst.tx(ctx, func(context.Context, *sql.Tx) error { return nil })
			})
		}, ErrLockOrder},
		{"instance read inside a cell transaction", func(ctx context.Context) error {
			return f.alpha.tx(ctx, func(ctx context.Context, _ *sql.Tx) error {
				_, err := f.inst.ShadowRevoked(ctx, f.annCred.ID, f.alpha.ID)
				return err
			})
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run(f.ctx)
			if tc.want == nil && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if f.terminal(f.annCred.ID, f.alpha) {
		t.Error("a refused instance write committed")
	}
	if f.access(f.annTok, "alpha") == false {
		t.Error("a refused cell write committed")
	}
}

// TestLockOrderConcurrent runs every kind of cross-database writer at once
// (joins, whose cell transaction reads the instance; instance revokes and
// generation bumps with their fan-out; guarded disables, which read the
// instance inside a cell transaction; requests that mint and rekey; repair
// passes) and fails if anything deadlocks. Run it under -race.
func TestLockOrderConcurrent(t *testing.T) {
	f := newFixture(t)
	f.makeOwner(f.alpha, f.annA)
	const members = 6
	type member struct {
		acct Account
		tok  string
		cred Credential
	}
	ms := make([]member, members)
	for i := range ms {
		ms[i].acct = f.account(fmt.Sprintf("m%d", i))
		ms[i].cred, ms[i].tok = f.issue(ms[i].acct, audienceInstance)
	}
	codes := map[string][]string{}
	for _, cid := range []string{"c-alpha", "c-bravo"} {
		for range ms {
			code, err := f.rt.CreateCode(f.ctx, cid, CodeInvite, 1, 0)
			if err != nil {
				t.Fatal(err)
			}
			codes[cid] = append(codes[cid], code)
		}
	}
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Minute)
	defer cancel()
	var wg sync.WaitGroup
	errc := make(chan error, 64)
	report := func(err error) {
		if err != nil && !errors.Is(err, ErrLastOwner) {
			select {
			case errc <- err:
			default:
			}
		}
	}
	for i := range ms {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m := ms[i]
			for _, cid := range []string{"c-alpha", "c-bravo"} {
				_, err := f.rt.Join(ctx, m.acct.ID, codes[cid][i], fmt.Sprintf("m%d", i))
				report(err)
			}
			for round := 0; round < 3; round++ {
				f.access(m.tok, "alpha")
				f.access(m.tok, "bravo")
				report(f.rt.RevokeShadowIn(ctx, m.cred.ID, "c-bravo"))
				report(f.rt.ChangeAccountAuth(ctx, m.acct.ID, AuthPassword))
				c, tok, err := f.inst.IssueCredential(ctx, m.acct.ID, audienceInstance, nil)
				report(err)
				m.cred, m.tok = c, tok
			}
		}(i)
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			report(f.alpha.DisableGuarded(ctx, f.inst, f.annA, nil))
			_, err := f.rt.RepairPass(ctx, false)
			report(err)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			report(f.inst.BumpGeneration(ctx, f.dora.ID))
			report(f.rt.ChangeAccountAuth(ctx, f.ben.ID, AuthSignOutAll))
		}
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("deadlock: concurrent cross-database writers did not finish")
	}
	close(errc)
	for err := range errc {
		t.Errorf("concurrent writer: %v", err)
	}
	if _, err := f.rt.RepairPass(f.ctx, true); err != nil {
		t.Fatal(err)
	}
	if n, err := f.rt.RepairPass(f.ctx, false); err != nil || n != 0 {
		t.Errorf("not converged after the storm: %d, %v", n, err)
	}
	for i := range ms {
		if f.linkState(ms[i].acct, "c-alpha") != "live" || f.linkState(ms[i].acct, "c-bravo") != "live" {
			t.Errorf("m%d: joins did not all land", i)
		}
	}
}

// TestOwnerGuardWriteSkew: the lock order rules out deadlock, not write
// skew. A guarded disable in the cell counts another owner as able to sign
// in; before the cell commits, the instance disables that owner's account.
// Both commit, and the community has no owner able to sign in. The guard
// cannot be atomic across the two databases without an instance
// transaction reading a cell, which the rule forbids; D4b's break-glass
// (disable of an account holding owner authority, ownership transfer) is
// what recovers it.
func TestOwnerGuardWriteSkew(t *testing.T) {
	f := newFixture(t)
	f.makeOwner(f.alpha, f.annA)
	f.makeOwner(f.alpha, f.doraA)
	err := f.alpha.DisableGuarded(f.ctx, f.inst, f.annA, func() {
		if err := f.rt.ChangeAccountAuth(context.Background(), f.dora.ID, AuthDisable); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatalf("guarded disable: %v", err)
	}
	able := 0
	for _, pid := range []int64{f.annA, f.doraA} {
		ref, _, _ := f.alpha.LinkRef(f.ctx, pid)
		enabled := f.enabled(f.alpha, pid)
		ok, _ := f.inst.ownerAbleToSignIn(f.ctx, f.alpha.ID, ref)
		if enabled && ok {
			able++
		}
	}
	if able != 0 {
		t.Fatalf("expected the skew (no owner able to sign in), got %d", able)
	}
	t.Log("write skew reproduced: both commits landed, alpha has no owner able to sign in")
	// Sequentially, the guard holds.
	g := newFixture(t)
	g.makeOwner(g.alpha, g.annA)
	g.makeOwner(g.alpha, g.doraA)
	if err := g.rt.ChangeAccountAuth(g.ctx, g.dora.ID, AuthDisable); err != nil {
		t.Fatal(err)
	}
	if err := g.alpha.DisableGuarded(g.ctx, g.inst, g.annA, nil); !errors.Is(err, ErrLastOwner) {
		t.Errorf("sequential guarded disable = %v, want ErrLastOwner", err)
	}
}

// TestTerminalWrittenCellRevokeRefused: the sole owner signs out of one
// community. The router writes the terminal record; the cell's last-owner
// guard refuses its own revoke. Access is gone at once; the repair pass
// finishes the cell side through the guard-free path, and the pair never
// comes back. A new sign-in enters again.
func TestTerminalWrittenCellRevokeRefused(t *testing.T) {
	for _, mode := range []CrashMode{0, CrashFail, CrashKill} {
		name := "no crash"
		if mode != 0 {
			name = "signout/1+ " + mode.String()
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.makeOwner(f.alpha, f.annA)
			f.use(f.annTok, "alpha")
			if mode != 0 {
				f.rt.SetInjector(FailAt("signout/1+", mode))
			}
			var a answer
			killed, _ := runCrashing(func() error {
				a = f.do("DELETE", "/c/alpha/v1/credentials/current", f.annTok, nil)
				return nil
			})
			f.rt.SetInjector(nil)
			if mode == 0 && a.code != http.StatusConflict {
				t.Fatalf("sign-out = %d %s, want 409 from the cell's guard", a.code, a.body)
			}
			if mode == CrashKill {
				if !killed {
					t.Fatal("not killed")
				}
				f.reopen()
			}
			if f.access(f.annTok, "alpha") {
				t.Fatal("sole owner still signed in after the terminal record")
			}
			if !f.terminal(f.annCred.ID, f.alpha) {
				t.Fatal("terminal record missing")
			}
			if mode == CrashKill {
				if err := f.rt.Start(f.ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := f.rt.Repair(f.ctx); err != nil {
				t.Fatal(err)
			}
			if n, _ := f.rt.RepairPass(f.ctx, false); n != 0 {
				t.Errorf("not converged: %d", n)
			}
			if sh := f.shadowOf(f.alpha, f.annCred.ID); !sh.Revoked {
				t.Error("repair did not finish the refused cell revoke")
			}
			if f.access(f.annTok, "alpha") || f.countShadows(f.alpha, f.annCred.ID) != 1 {
				t.Error("pair re-entered or re-minted")
			}
			f.use(f.annTok, "bravo")
			f.advance(time.Second)
			_, fresh := f.issue(f.ann, audienceInstance)
			f.use(fresh, "alpha")
		})
	}
	t.Run("removal of the sole owner stays removing", func(t *testing.T) {
		// Removal step 2 runs today's DisablePrincipal, whose guard refuses
		// the only operator. The link stays "removing" (no access) and
		// every repair pass retries and fails: P3 needs DisableGuarded
		// (owners able to sign in, counted from the instance) on this path.
		f := newFixture(t)
		f.makeOwner(f.alpha, f.annA)
		f.use(f.annTok, "alpha")
		if err := f.rt.RemoveMember(f.ctx, "remove", f.ann.ID, "c-alpha"); err == nil {
			t.Fatal("removal of the sole owner succeeded")
		}
		if f.access(f.annTok, "alpha") {
			t.Error("access after a refused removal")
		}
		if got := f.linkState(f.ann, "c-alpha"); got != "removing" {
			t.Errorf("link = %q, want removing", got)
		}
		if err := f.rt.Repair(f.ctx); err == nil {
			t.Error("repair converged on a removal it cannot finish")
		}
		f.use(f.annTok, "bravo")
	})
}

// TestFanOutWindowBound: the one place shadows leave cell state live after
// the instance revoked: a cell's background jobs (push liveness, voice
// holders) until the fan-out runs. Bound: zero after a successful
// synchronous fan-out; at most one repair tick (RepairInterval) after a
// failed one; and none at start, because Start repairs before jobs run.
func TestFanOutWindowBound(t *testing.T) {
	setup := func(t *testing.T) (*fixture, string) {
		f := newFixture(t)
		f.use(f.annTok, "alpha")
		sh := f.shadowOf(f.alpha, f.annCred.ID)
		reg, err := f.alpha.Store.CreatePushRegistration(f.ctx, sh.ID, pushTarget("w"), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return f, reg.ID
	}
	live := func(f *fixture, reg string) bool {
		ok, err := f.alpha.Store.PushRegistrationLive(f.ctx, reg, time.Now())
		if err != nil {
			f.t.Fatal(err)
		}
		return ok
	}
	t.Run("synchronous fan-out: no window", func(t *testing.T) {
		f, reg := setup(t)
		if err := f.rt.ChangeAccountAuth(f.ctx, f.ann.ID, AuthSignOutAll); err != nil {
			t.Fatal(err)
		}
		if live(f, reg) {
			t.Error("push live after a successful fan-out")
		}
	})
	t.Run("failed fan-out: one repair tick", func(t *testing.T) {
		f, reg := setup(t)
		f.rt.SetInjector(FailAt("auth/2.alpha", CrashFail))
		if err := f.rt.ChangeAccountAuth(f.ctx, f.ann.ID, AuthSignOutAll); err == nil {
			t.Fatal("fan-out failure not reported")
		}
		f.rt.SetInjector(nil)
		if f.access(f.annTok, "alpha") {
			t.Fatal("request path not refused at once")
		}
		if !live(f, reg) {
			t.Fatal("expected the window: push still live in the cell")
		}
		tick := make(chan time.Time)
		passes := make(chan int)
		ctx, cancel := context.WithCancel(f.ctx)
		defer cancel()
		go f.rt.RunRepairLoop(ctx, tick, passes)
		start := time.Now()
		tick <- start
		n := <-passes
		took := time.Since(start)
		if n == 0 || live(f, reg) {
			t.Fatalf("one tick did not close the window (actions %d)", n)
		}
		t.Logf("window closed by one pass (%d actions) in %v; bound = RepairInterval (%v) + one pass", n, took, RepairInterval)
		if took >= RepairInterval {
			t.Errorf("one pass took %v, longer than the interval", took)
		}
	})
	t.Run("kill during fan-out: closed before jobs start", func(t *testing.T) {
		f, reg := setup(t)
		f.rt.SetInjector(FailAt("auth/2.alpha", CrashKill))
		if killed, _ := runCrashing(func() error { return f.rt.ChangeAccountAuth(f.ctx, f.ann.ID, AuthSignOutAll) }); !killed {
			t.Fatal("not killed")
		}
		f.reopen()
		if f.alpha.JobsRunning() {
			t.Fatal("jobs running before the start-up pass")
		}
		if err := f.rt.Start(f.ctx); err != nil {
			t.Fatal(err)
		}
		if !f.alpha.JobsRunning() {
			t.Fatal("jobs did not start")
		}
		if live(f, reg) {
			t.Error("jobs started with a revoked shadow still live")
		}
	})
}

// TestRestartedRouterRekeys: shadow bearers live only in the router's
// memory. A restarted router rekeys each pair on first use (one cell write,
// no new shadow), and the old process's bearer is dead in the cell.
func TestRestartedRouterRekeys(t *testing.T) {
	f := newFixture(t)
	f.use(f.annTok, "alpha")
	f.use(f.annTok, "bravo")
	sh := f.shadowOf(f.alpha, f.annCred.ID)
	f.rt.mu.Lock()
	old := f.rt.bearers[bearerKey{f.alpha.ID, sh.ID}]
	f.rt.mu.Unlock()
	if old == "" {
		t.Fatal("no cached bearer")
	}
	f.restart()
	for _, slug := range []string{"alpha", "bravo"} {
		if p := f.whoami("/c/"+slug+"/v1/whoami", f.annTok); p.Name != "ann" {
			t.Errorf("%s after restart = %+v", slug, p)
		}
	}
	if n := f.countShadows(f.alpha, f.annCred.ID); n != 1 {
		t.Errorf("shadows = %d, want 1 (rekeyed, not re-minted)", n)
	}
	req := httptest.NewRequest("GET", "/v1/whoami", nil)
	req.Header.Set("Authorization", "Bearer "+old)
	rec := httptest.NewRecorder()
	f.alpha.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("old process's bearer in the cell = %d, want 401", rec.Code)
	}
}

// TestRestoreSkewedSnapshot (I-38, the DR row): bravo is restored from a
// file in which carol's principal id belongs to someone else. Carol's link
// is suspended, she gets 404, nobody gains her link, and repair never
// rebinds it.
func TestRestoreSkewedSnapshot(t *testing.T) {
	f := newFixture(t)
	base := filepath.Join(f.dir, "base.db")
	if err := f.bravo.Snapshot(f.ctx, base); err != nil {
		t.Fatal(err)
	}
	// A divergent backup: principal 3 is mallory, with an instance_link
	// ref of its own.
	forkDir := filepath.Join(f.dir, "fork")
	fork, err := OpenCell(f.ctx, "c-bravo", "bravo", forkDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := fork.Close(); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(base, filepath.Join(forkDir, "conch.db")); err != nil {
		t.Fatal(err)
	}
	if fork, err = OpenCell(f.ctx, "c-bravo", "bravo", forkDir); err != nil {
		t.Fatal(err)
	}
	mallory := f.principal(fork, "mallory")
	ref, _ := newRef()
	if err := fork.SetLinkRef(f.ctx, mallory, ref); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(f.dir, "skewed.db")
	if err := fork.Snapshot(f.ctx, snap); err != nil {
		t.Fatal(err)
	}
	_ = fork.Close()

	carolP := f.principal(f.bravo, "carol")
	if carolP != mallory {
		t.Fatalf("ids do not collide: %d %d", carolP, mallory)
	}
	carol := f.account("carol")
	f.link(carol, f.bravo, carolP)
	f.advance(time.Second)
	if err := f.rt.RestoreCommunity(f.ctx, "c-bravo", snap); err != nil {
		t.Fatal(err)
	}
	f.refresh()
	f.advance(time.Second)
	_, tok := f.issue(carol, audienceInstance)
	if a := f.do("GET", "/c/bravo/v1/whoami", tok, nil); a.code != http.StatusNotFound {
		t.Errorf("carol after the skewed restore = %d, want 404", a.code)
	}
	if got := f.linkState(carol, "c-bravo"); got != "suspended" {
		t.Errorf("carol's link = %q, want suspended", got)
	}
	for i := 0; i < 2; i++ {
		if err := f.rt.Repair(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.linkState(carol, "c-bravo"); got != "suspended" {
		t.Errorf("repair rebound carol's link: %q", got)
	}
	if f.count(f.inst.db, `SELECT COUNT(*) FROM membership_links WHERE community_id = 'c-bravo' AND principal_id = ? AND state = 'live'`, mallory) != 0 {
		t.Error("someone holds a live link to the reused id")
	}
	_, benFresh := f.issue(f.ben, audienceInstance)
	f.use(benFresh, "bravo")
}
