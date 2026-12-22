package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// proofColumns reads credential id's recent_auth_since and recent_auth_until.
func proofColumns(t *testing.T, s *Store, id int64) (since, until sql.NullInt64) {
	t.Helper()
	if err := s.db.QueryRow("SELECT recent_auth_since, recent_auth_until FROM credentials WHERE id = ?", id).Scan(&since, &until); err != nil {
		t.Fatal(err)
	}
	return since, until
}

// msAfter is the column value of t0 + d, or NULL for a nil d.
func msAfter(t0 time.Time, d *time.Duration) sql.NullInt64 {
	if d == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t0.Add(*d).UnixMilli(), Valid: true}
}

func after(d time.Duration) *time.Duration { return &d }

// TestRecentAuthSlide pins the slide of ADR-012's step-up amendment, item 3:
// one guarded, forward-only update that moves a proof's end to ten minutes
// after each use, never earlier than it was, never past 30 minutes after the
// proof was made, and never re-creates a proof that has run out, been
// cleared, or has no start time. The start time never moves.
func TestRecentAuthSlide(t *testing.T) {
	ctx := context.Background()
	const m = time.Minute
	tests := []struct {
		name string
		// since and until are the proof as stored, after t0; nil is NULL.
		since, until *time.Duration
		// uses are the successful uses, after t0, in order.
		uses []time.Duration
		// want is the end after the uses, after t0; nil is NULL.
		want *time.Duration
		// standsAt is a moment, after t0, at which the proof must still
		// stand; endsAt one at which it must not.
		standsAt, endsAt time.Duration
	}{
		{name: "a use within ten minutes moves the end to ten minutes after it",
			since: after(0), until: after(10 * m), uses: []time.Duration{3 * m}, want: after(13 * m), standsAt: 12 * m, endsAt: 13 * m},
		{name: "uses in a row extend it",
			since: after(0), until: after(10 * m), uses: []time.Duration{9 * m, 18 * m}, want: after(28 * m), standsAt: 27 * m, endsAt: 28 * m},
		{name: "at the cap it stops at 30 minutes after the proof",
			since: after(0), until: after(10 * m), uses: []time.Duration{9 * m, 18 * m, 27 * m}, want: after(30 * m), standsAt: 30*m - time.Millisecond, endsAt: 30 * m},
		{name: "past the cap a use changes nothing",
			since: after(0), until: after(10 * m), uses: []time.Duration{9 * m, 18 * m, 27 * m, 29 * m, 30 * m, 31 * m}, want: after(30 * m), endsAt: 30 * m},
		{name: "a proof that has run out is not revived",
			since: after(0), until: after(10 * m), uses: []time.Duration{10 * m, 11 * m}, want: after(10 * m), endsAt: 10 * m},
		{name: "an end is never moved earlier",
			since: after(0), until: after(25 * m), uses: []time.Duration{2 * m}, want: after(25 * m), standsAt: 24 * m, endsAt: 25 * m},
		{name: "a proof with no start time never slides",
			until: after(10 * m), uses: []time.Duration{1 * m, 5 * m, 9 * m}, want: after(10 * m), standsAt: 9 * m, endsAt: 10 * m},
		{name: "a cleared proof is not re-created",
			uses: []time.Duration{0, 1 * m}, endsAt: 0},
		{name: "an end cleared alone is not re-created from a start time",
			since: after(0), uses: []time.Duration{0, 1 * m}, endsAt: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			p, err := s.CreatePrincipal(ctx, PrincipalHuman, "alice")
			if err != nil {
				t.Fatal(err)
			}
			c, _, err := s.CreateRenewableCredential(ctx, "system", p.ID, "browser", 30*24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			t0 := time.Now().Truncate(time.Millisecond)
			if _, err := s.db.ExecContext(ctx, "UPDATE credentials SET recent_auth_since = ?, recent_auth_until = ? WHERE id = ?",
				msAfter(t0, tt.since), msAfter(t0, tt.until), c.ID); err != nil {
				t.Fatal(err)
			}
			for _, u := range tt.uses {
				if err := s.SlideRecentAuth(ctx, c.ID, t0.Add(u)); err != nil {
					t.Fatalf("slide at +%v: %v", u, err)
				}
			}
			since, until := proofColumns(t, s, c.ID)
			if want := msAfter(t0, tt.since); since != want {
				t.Errorf("recent_auth_since = %v, want %v: a slide never moves the start", since, want)
			}
			if want := msAfter(t0, tt.want); until != want {
				t.Errorf("recent_auth_until = %v, want %v", until, want)
			}
			if tt.standsAt != 0 {
				if ok, err := s.RecentAuthStands(ctx, c.ID, t0.Add(tt.standsAt)); err != nil || !ok {
					t.Errorf("stands at +%v = %v, %v; want true", tt.standsAt, ok, err)
				}
			}
			if ok, err := s.RecentAuthStands(ctx, c.ID, t0.Add(tt.endsAt)); err != nil || ok {
				t.Errorf("stands at +%v = %v, %v; want false", tt.endsAt, ok, err)
			}
		})
	}
}

// A proof is made with its start time: a re-authentication and an
// operator's sign-in with both factors record recent_auth_since beside
// recent_auth_until, ten minutes apart.
func TestRecentAuthRecordsItsStart(t *testing.T) {
	w := newRecoveryWorld(t)
	until, err := w.s.RecordRecentAuth(w.ctx, LoginIssue{PrincipalID: w.alice.ID, Record: testRecord("alice")}, w.aliceA, w.now)
	if err != nil {
		t.Fatal(err)
	}
	since, stored := proofColumns(t, w.s, w.aliceA)
	if !since.Valid || since.Int64 != w.now.UnixMilli() || !stored.Valid || stored.Int64 != until.UnixMilli() ||
		until.Sub(w.now) != schema.RecentAuthLifetimeSeconds*time.Second {
		t.Errorf("proof = since %v, until %v (returned %v); want since %v and ten minutes on", since, stored, until, w.now)
	}
	// Another of hers holds nothing: a proof is bound to the one credential.
	if since, until := proofColumns(t, w.s, w.aliceB); since.Valid || until.Valid {
		t.Errorf("another credential's proof = %v, %v; want none", since, until)
	}
}

// A store check that needs a proof slides it only when the write it guards
// commits: a device link made slides it, one refused after the proof was
// read (too many open device links) does not; a kept sign-in's decision
// slides it, a refused duplicate decision does not.
func TestRecentAuthSlidesOnlyOnCommit(t *testing.T) {
	const m = time.Minute
	life := schema.RecentAuthLifetimeSeconds * time.Second
	t.Run("device link", func(t *testing.T) {
		for _, tt := range []struct {
			name    string
			full    bool
			wantErr error
			want    time.Duration
		}{
			{"made: slides", false, nil, 15 * m},
			{"refused after the check: does not", true, ErrTooManyDeviceLinks, 10 * m},
		} {
			t.Run(tt.name, func(t *testing.T) {
				w := newRecoveryWorld(t)
				if err := setRecentAuthTx(w.ctx, w.s.db, w.aliceA, w.now); err != nil {
					t.Fatal(err)
				}
				if tt.full {
					for range schema.MaxOpenDeviceLinks {
						if _, err := w.s.CreateDeviceLink(w.ctx, "system", w.alice.ID, w.aliceA, schema.CreateDeviceLinkRequestV1{}, w.now); err != nil {
							t.Fatal(err)
						}
					}
				}
				_, err := w.s.CreateDeviceLink(w.ctx, "system", w.alice.ID, w.aliceA, schema.CreateDeviceLinkRequestV1{}, w.now.Add(5*m))
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("CreateDeviceLink = %v, want %v", err, tt.wantErr)
				}
				if _, until := proofColumns(t, w.s, w.aliceA); until.Int64 != w.now.Add(tt.want).UnixMilli() {
					t.Errorf("end = %v, want +%v", time.UnixMilli(until.Int64).Sub(w.now), tt.want)
				}
			})
		}
	})
	t.Run("kept decision", func(t *testing.T) {
		ctx := context.Background()
		f := newAIAdminFixture(t)
		f.seatDecider(t, f.op.ID)
		now := time.Now().Truncate(time.Millisecond)
		cred := keptCredential(t, f.s, f.op.ID)
		if err := setRecentAuthTx(ctx, f.s.db, cred, now); err != nil {
			t.Fatal(err)
		}
		at := now.Add(5 * m)
		decideCtx := WithDecidingCredential(ctx, cred, func() time.Time { return at })
		// Two decisions needed: the duplicate below is refused at its insert,
		// after the proof was read and slid in its transaction.
		a := f.gatedApproval(t, f.agent.ID, 2)
		if _, _, err := f.s.CastMemberDecision(decideCtx, a.ID, f.op.ID, "run", "x"); err != nil {
			t.Fatal(err)
		}
		if _, until := proofColumns(t, f.s, cred); until.Int64 != at.Add(life).UnixMilli() {
			t.Errorf("after a decision: end = %v, want ten minutes after it", time.UnixMilli(until.Int64).Sub(now))
		}
		at = now.Add(8 * m)
		if _, _, err := f.s.CastMemberDecision(decideCtx, a.ID, f.op.ID, "run", "x"); !errors.Is(err, ErrDuplicateDecision) {
			t.Fatalf("a second decision by the same person = %v, want ErrDuplicateDecision", err)
		}
		if _, until := proofColumns(t, f.s, cred); until.Int64 != now.Add(5*m).Add(life).UnixMilli() {
			t.Errorf("after a refused decision: end = %v, want it unmoved at +15m", time.UnixMilli(until.Int64).Sub(now))
		}
	})
}

// keptCredential makes principalID a kept sign-in, as a desktop's is stored.
func keptCredential(t *testing.T, s *Store, principalID int64) int64 {
	t.Helper()
	ctx := context.Background()
	c, _, err := s.CreateCredential(ctx, principalActor(principalID), principalID, "kept", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE credentials SET kept = 1, device_name = 'Desk', idle_ms = ?, self_made = 1 WHERE id = ?",
		(14 * 24 * time.Hour).Milliseconds(), c.ID); err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// An approval decided from a kept sign-in records, in its decision_cast
// audit detail, when the proof it was decided under was made; one made
// before the slide existed says unknown; any other credential's records
// nothing of a proof.
func TestKeptDecisionAuditsTheProofStart(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		kept   bool
		legacy bool // a proof with no start time
		want   func(since time.Time) string
	}{
		{"kept", true, false, func(since time.Time) string {
			return " proof_since=" + since.UTC().Format(time.RFC3339Nano)
		}},
		{"kept, a proof from before the slide", true, true, func(time.Time) string { return " proof_since=unknown" }},
		{"not kept", false, false, func(time.Time) string { return "" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAIAdminFixture(t)
			f.seatDecider(t, f.op.ID)
			now := time.Now().Truncate(time.Millisecond)
			var cred int64
			if tt.kept {
				cred = keptCredential(t, f.s, f.op.ID)
			} else {
				c, _, err := f.s.CreateCredential(ctx, principalActor(f.op.ID), f.op.ID, "own", nil)
				if err != nil {
					t.Fatal(err)
				}
				cred = c.ID
			}
			since := now.Add(-3 * time.Minute)
			if err := setRecentAuthTx(ctx, f.s.db, cred, since); err != nil {
				t.Fatal(err)
			}
			if tt.legacy {
				if _, err := f.s.db.ExecContext(ctx, "UPDATE credentials SET recent_auth_since = NULL WHERE id = ?", cred); err != nil {
					t.Fatal(err)
				}
			}
			a := f.gatedApproval(t, f.agent.ID, 1)
			decideCtx := WithDecidingCredential(ctx, cred, func() time.Time { return now })
			if _, res, err := f.s.CastMemberDecision(decideCtx, a.ID, f.op.ID, "run", "ok"); err != nil || res == nil {
				t.Fatalf("decision = %v, %v; want resolved", res, err)
			}
			var details []string
			for _, e := range allAuditEvents(t, f.s) {
				if e.Action == AuditDecisionCast && e.Subject == approvalSubject(a.ID) {
					details = append(details, e.Detail)
				}
			}
			want := `option=run reason="ok"` + tt.want(since)
			if len(details) != 1 || details[0] != want {
				t.Errorf("decision_cast details = %q, want [%q]", details, want)
			}
		})
	}
}

// Every clearing path ends both values in one statement (step-up
// amendment, item 3): after a password change, a reset, a sign-out
// everywhere, a switch of the operator policy, a restore and a role change,
// recent_auth_since and recent_auth_until are both NULL on every proof the
// path covers, no slide brings one back, and no proof stands.
func TestRecentAuthClearsEndBothValues(t *testing.T) {
	tests := []struct {
		name  string
		clear func(w *recoveryWorld)
	}{
		{"a password change", func(w *recoveryWorld) {
			// Made on aliceA, which is rotated; aliceB holds the proof.
			if _, err := w.s.ChangePassword(w.ctx, principalActor(w.alice.ID), w.change(w.aliceA, testRecord("new")), w.now); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"a reset", func(w *recoveryWorld) {
			l := w.link(schema.SignInLinkPurposeReset, w.alice)
			if _, err := w.s.ResetPassword(w.ctx, HashSignInLinkCode(l.Code), testRecord("new"), w.now); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"a sign-out everywhere", func(w *recoveryWorld) {
			if _, err := w.s.RevokeAllCredentials(w.ctx, principalActor(w.alice.ID), w.alice.ID); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"an operator policy switch", func(w *recoveryWorld) {
			for _, passwordOnly := range []bool{true, false} {
				if _, err := w.s.StartMode(w.ctx, ModeNormal, passwordOnly, w.now); err != nil {
					w.t.Fatal(err)
				}
			}
		}},
		{"a restore", func(w *recoveryWorld) {
			if _, err := w.s.InvalidateRestored(w.ctx, w.now); err != nil {
				w.t.Fatal(err)
			}
		}},
		{"a role change", func(w *recoveryWorld) {
			if _, err := w.s.SetRole(w.ctx, principalActor(w.op.ID), w.op.ID, w.alice.ID, RoleOperator, nil); err != nil {
				w.t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRecoveryWorld(t)
			for _, id := range []int64{w.aliceA, w.aliceB} {
				if err := setRecentAuthTx(w.ctx, w.s.db, id, w.now); err != nil {
					t.Fatal(err)
				}
			}
			tt.clear(w)
			for _, id := range []int64{w.aliceA, w.aliceB} {
				for _, at := range []time.Time{w.now, w.now.Add(time.Minute)} {
					if err := w.s.SlideRecentAuth(w.ctx, id, at); err != nil {
						t.Fatal(err)
					}
				}
				if since, until := proofColumns(t, w.s, id); since.Valid || until.Valid {
					t.Errorf("credential %d after %s: since %v, until %v; want both NULL", id, tt.name, since, until)
				}
				if ok, err := w.s.RecentAuthStands(w.ctx, id, w.now); err != nil || ok {
					t.Errorf("credential %d after %s: proof stands = %v, %v", id, tt.name, ok, err)
				}
			}
		})
	}
}

// A clear racing a slide always wins: run concurrently, and in both orders
// in one transaction each, a slide and a clear of the same proof leave both
// columns NULL and the proof standing nowhere after.
func TestRecentAuthClearRacingASlide(t *testing.T) {
	clear := func(w *recoveryWorld, tx execer) error {
		_, err := bumpAuthGenerationTx(w.ctx, tx, "system", w.alice.ID, "password_changed", w.now)
		return err
	}
	slide := func(w *recoveryWorld, tx execer) error {
		return slideRecentAuthTx(w.ctx, tx, w.aliceA, w.now.Add(time.Minute))
	}
	check := func(t *testing.T, w *recoveryWorld) {
		t.Helper()
		if since, until := proofColumns(t, w.s, w.aliceA); since.Valid || until.Valid {
			t.Errorf("since %v, until %v; want both NULL", since, until)
		}
		if ok, err := w.s.RecentAuthStands(w.ctx, w.aliceA, w.now.Add(time.Minute)); err != nil || ok {
			t.Errorf("proof stands = %v, %v; want false", ok, err)
		}
	}
	for _, order := range []string{"slide then clear", "clear then slide"} {
		t.Run(order, func(t *testing.T) {
			w := newRecoveryWorld(t)
			if err := setRecentAuthTx(w.ctx, w.s.db, w.aliceA, w.now); err != nil {
				t.Fatal(err)
			}
			first, second := slide, clear
			if order == "clear then slide" {
				first, second = clear, slide
			}
			for _, step := range []func(*recoveryWorld, execer) error{first, second} {
				if err := w.s.withImmediateTx(w.ctx, func(tx execer) error { return step(w, tx) }); err != nil {
					t.Fatal(err)
				}
			}
			check(t, w)
		})
	}
	t.Run("concurrently", func(t *testing.T) {
		for i := range 20 {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				w := newRecoveryWorld(t)
				if err := setRecentAuthTx(w.ctx, w.s.db, w.aliceA, w.now); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				errs := make(chan error, 8)
				for j := range 8 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						switch {
						case j == 4:
							errs <- w.s.withImmediateTx(w.ctx, func(tx execer) error { return clear(w, tx) })
						case j%2 == 0:
							errs <- w.s.SlideRecentAuth(w.ctx, w.aliceA, w.now.Add(time.Minute))
						default:
							errs <- w.s.withImmediateTx(w.ctx, func(tx execer) error { return slide(w, tx) })
						}
					}()
				}
				wg.Wait()
				close(errs)
				for err := range errs {
					if err != nil {
						t.Fatal(err)
					}
				}
				check(t, w)
			})
		}
	})
}

// TestRecentAuthSinceMigration: a database at the schema before the column
// (migration 76) holding a standing proof is migrated with that proof's start
// time NULL, so the proof never slides and ends at its original ten minutes.
func TestRecentAuthSinceMigration(t *testing.T) {
	const pre = 76
	if namedMigrations[pre].name != "recent_auth_since" {
		t.Fatalf("migration %d is %q, want recent_auth_since", pre+1, namedMigrations[pre].name)
	}
	now := time.Now().Truncate(time.Millisecond)
	made := now.Add(-4 * time.Minute)
	end := made.Add(schema.RecentAuthLifetimeSeconds * time.Second)
	seed := []string{
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(1, 'human', 'alice', 'alice', 'alice', 'member', 0, 1, 0, 1)`,
		fmt.Sprintf(`INSERT INTO credentials (id, principal_id, label, token_hash, created_at, expires_at, renew_ms, recent_auth_until)
			VALUES (10, 1, 'browser', 'h10', 1, %d, %d, %d)`,
			now.Add(30*24*time.Hour).UnixMilli(), (30 * 24 * time.Hour).Milliseconds(), end.UnixMilli()),
	}
	s, _ := migrateTo(t, pre, seed)
	since, until := proofColumns(t, s, 10)
	if since.Valid || !until.Valid || until.Int64 != end.UnixMilli() {
		t.Fatalf("after the migration: since %v, until %v; want NULL and the original end", since, until)
	}
	ctx := context.Background()
	if ok, err := s.RecentAuthStands(ctx, 10, now); err != nil || !ok {
		t.Fatalf("the proof stands = %v, %v at the migration; want true", ok, err)
	}
	for _, at := range []time.Time{now, now.Add(5 * time.Minute)} {
		if err := s.SlideRecentAuth(ctx, 10, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, until := proofColumns(t, s, 10); until.Int64 != end.UnixMilli() {
		t.Errorf("a proof from before the migration slid to %v, want it at %v", time.UnixMilli(until.Int64), end)
	}
	if ok, err := s.RecentAuthStands(ctx, 10, end); err != nil || ok {
		t.Errorf("the proof stands = %v, %v at its original end; want false", ok, err)
	}
}
