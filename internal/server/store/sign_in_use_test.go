package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3638: noting that a sign-in was used writes only when something is
// due, and never decides whether the request is answered.

// usedSignIn is one idle-bounded sign-in and the clock it is used at.
type usedSignIn struct {
	s         *Store
	id        int64
	principal int64
	token     string
	now       time.Time // the credential clock; set it between uses only
	created   time.Time
}

// usedSignIns are the kinds of sign-in with an idle bound, each with the
// bounds and the step it must have.
var usedSignIns = []struct {
	name             string
	kept             bool
	hard, idle, step time.Duration
	make             func(t *testing.T, u *usedSignIn)
}{
	{"guest", false, 24 * time.Hour, time.Hour, time.Minute, makeGuestUsed(time.Hour)},
	{"guest at the shortest idle time", false, 24 * time.Hour, time.Minute, 15 * time.Second, makeGuestUsed(time.Minute)},
	{"operator's browser session", false, 12 * time.Hour, time.Hour, time.Minute, makeOperatorUsed(KeepSignIn{}, 0)},
	{"kept on a desktop", true, 30 * 24 * time.Hour, 14 * 24 * time.Hour, time.Hour,
		makeOperatorUsed(KeepSignIn{Client: schema.SignInClientDesktop, Device: "Desk"}, 0)},
	{"kept on a phone", true, 14 * 24 * time.Hour, 7 * 24 * time.Hour, time.Hour,
		makeOperatorUsed(KeepSignIn{Client: schema.SignInClientAndroid, Device: "Phone"}, 0)},
	{"kept, with a short idle time", true, 30 * 24 * time.Hour, 2 * time.Minute, 30 * time.Second,
		makeOperatorUsed(KeepSignIn{Client: schema.SignInClientDesktop, Device: "Desk"}, 2*time.Minute)},
}

func makeGuestUsed(idle time.Duration) func(*testing.T, *usedSignIn) {
	return func(t *testing.T, u *usedSignIn) {
		f := newGuestFixture(t)
		u.now = time.Now().Truncate(time.Millisecond)
		setCredentialClock(t, &u.now)
		g, err := f.s.CreateGuest(f.ctx, "system", NewGuest{Origin: schema.GuestOriginAddress,
			Channels: []int64{f.general.ID}, Idle: idle, Absolute: 24 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		u.s, u.id, u.principal, u.token = f.s, g.Credential.ID, g.Principal.ID, g.Token
	}
}

func makeOperatorUsed(keep KeepSignIn, idle time.Duration) func(*testing.T, *usedSignIn) {
	return func(t *testing.T, u *usedSignIn) {
		w := newLoginWorld(t)
		u.now = w.now.Truncate(time.Millisecond)
		setCredentialClock(t, &u.now)
		out, err := w.s.CompleteTOTPLogin(context.Background(),
			TOTPLogin{ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(100), Keep: keep}, u.now)
		if err != nil {
			t.Fatal(err)
		}
		if idle != 0 {
			w.exec(t, "UPDATE credentials SET idle_ms = ? WHERE id = ?", idle.Milliseconds(), out.Credential.ID)
		}
		u.s, u.id, u.principal, u.token = w.s, out.Credential.ID, w.op.ID, out.Token
	}
}

func newUsedSignIn(t *testing.T, build func(*testing.T, *usedSignIn)) *usedSignIn {
	t.Helper()
	u := &usedSignIn{}
	build(t, u)
	u.created = u.now
	return u
}

// use is what the middleware does with a REST request (auth.go).
func (u *usedSignIn) use() error {
	_, cred, err := u.s.ResolveRequestCredential(context.Background(), u.token)
	if err == nil && cred.IdleBounded && !cred.Kept {
		u.s.NoteGuestUse(context.Background(), cred.ID)
	}
	return err
}

// recorded is the use the idle deadline counts from.
func (u *usedSignIn) recorded(t *testing.T) time.Time {
	t.Helper()
	var ms int64
	if err := u.s.db.QueryRow("SELECT COALESCE(last_used_at, created_at) FROM credentials WHERE id = ?", u.id).Scan(&ms); err != nil {
		t.Fatal(err)
	}
	return time.UnixMilli(ms)
}

func (u *usedSignIn) renewalAudits(t *testing.T) int {
	t.Helper()
	n := 0
	for _, e := range allAuditEvents(t, u.s) {
		if e.Action == string(schema.AuditActionCredentialRenewed) {
			n++
		}
	}
	return n
}

// captureLogs returns what is logged from now on.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

// onRead runs change once, right after the next resolve has read its row and
// before it renews anything: that is when it asks for the time. Every later
// look at the clock says later.
func (u *usedSignIn) onRead(t *testing.T, later time.Time, change func()) {
	t.Helper()
	prev := credentialNow
	t.Cleanup(func() { credentialNow = prev })
	at, asked := u.now, false
	credentialNow = func() time.Time {
		if asked {
			return later
		}
		asked = true
		change()
		return at
	}
}

// TestUseWaitsForNoWriter: while another writer holds the lock, a request
// with nothing due tries no write, and one whose renewal can't be written is
// answered all the same. A write that is tried here fails and is logged, so
// a silent log means that none was tried.
func TestUseWaitsForNoWriter(t *testing.T) {
	for _, kind := range usedSignIns {
		for _, tt := range []struct {
			name string
			at   time.Duration
			due  bool
		}{
			{"at once", 0, false},
			{"just before the step", kind.step - time.Millisecond, false},
			{"at the step", kind.step, true},
		} {
			t.Run(kind.name+"/"+tt.name, func(t *testing.T) {
				u := newUsedSignIn(t, kind.make)
				release := (&txStore{Store: u.s}).holdTurn(t)
				defer release()
				u.s.writeTurnWait = time.Millisecond
				u.now = u.created.Add(tt.at)
				logs := captureLogs(t)
				if err := u.use(); err != nil {
					t.Fatalf("a request of a live sign-in: %v", err)
				}
				want := 0
				if tt.due {
					want = 1
				}
				if got := strings.Count(logs.String(), "tries again"); got != want || strings.Count(logs.String(), "\n") != want {
					t.Errorf("%d writes tried and refused, want %d; log:\n%s", got, want, logs)
				}
				if strings.Contains(logs.String(), u.token) {
					t.Error("the token is in the log")
				}
				if got := u.recorded(t); !got.Equal(u.created) {
					t.Errorf("recorded use %v after the first, want none", got.Sub(u.created))
				}

				// The next request tries again.
				release()
				u.s.writeTurnWait = writeTurnWait
				if err := u.use(); err != nil {
					t.Fatal(err)
				}
				wantAt := u.created
				if tt.due {
					wantAt = u.now
				}
				if got := u.recorded(t); !got.Equal(wantAt) {
					t.Errorf("recorded use once the lock is free: %v, want %v", got.Sub(u.created), wantAt.Sub(u.created))
				}
			})
		}
	}
}

// TestIdleDeadlineMovesInSteps: whatever the kind, a sign-in ends its idle
// time after the last recorded use: at most a step before its idle time after
// the last use is over, and never after that. The last use here is the worst
// one, a moment short of a step after the recorded one.
func TestIdleDeadlineMovesInSteps(t *testing.T) {
	const ms = time.Millisecond
	for _, kind := range usedSignIns {
		t.Run(kind.name, func(t *testing.T) {
			u := newUsedSignIn(t, kind.make)
			for _, st := range []struct{ at, recorded time.Duration }{
				{ms, 0},
				{kind.step - ms, 0},
				{kind.step, kind.step},
				{kind.step + ms, kind.step},
				{2*kind.step - ms, kind.step},
				// The last moment before the idle deadline still counts.
				{kind.step + kind.idle - ms, kind.step + kind.idle - ms},
				{2*kind.step + kind.idle - 2*ms, kind.step + kind.idle - ms},
			} {
				u.now = u.created.Add(st.at)
				if err := u.use(); err != nil {
					t.Fatalf("at %v: %v", st.at, err)
				}
				if got := u.recorded(t).Sub(u.created); got != st.recorded {
					t.Fatalf("after the use at %v: recorded %v, want %v", st.at, got, st.recorded)
				}
			}
			lastUse, recorded := u.now, u.recorded(t)
			if early := lastUse.Sub(recorded); early < 0 || early >= kind.step {
				t.Fatalf("the idle deadline is %v before the idle time after the last use, want less than the step %v and not after it",
					early, kind.step)
			}
			deadline := recorded.Add(kind.idle)
			if hard := u.created.Add(kind.hard); deadline.After(hard) {
				deadline = hard // a phone's, after two idle times
			}
			for _, st := range []struct {
				at   time.Duration
				live bool
			}{{-ms, true}, {0, false}, {ms, false}, {kind.idle, false}} {
				u.now = deadline.Add(st.at)
				live, err := u.s.CredentialLive(context.Background(), u.id)
				if err != nil || live != st.live {
					t.Errorf("at the idle deadline %+v: live = %v, %v; want %v", st.at, live, err, st.live)
				}
				if st.live {
					continue
				}
				if err := u.use(); !errors.Is(err, ErrCredentialInvalid) {
					t.Errorf("a request at the idle deadline %+v = %v, want ErrCredentialInvalid", st.at, err)
				}
				if got := u.recorded(t); !got.Equal(recorded) {
					t.Errorf("a request at the idle deadline %+v moved it", st.at)
				}
			}
		})
	}
}

// TestHardDeadlineStays: uses all along the way never carry a sign-in past
// its hard deadline.
func TestHardDeadlineStays(t *testing.T) {
	for _, kind := range usedSignIns {
		t.Run(kind.name, func(t *testing.T) {
			u := newUsedSignIn(t, kind.make)
			hard := u.created.Add(kind.hard)
			if kind.idle < time.Hour {
				// Start near the end: a walk at this idle time is long.
				u.now = hard.Add(-10 * kind.idle)
				if _, err := u.s.db.Exec("UPDATE credentials SET last_used_at = ? WHERE id = ?", u.now.UnixMilli(), u.id); err != nil {
					t.Fatal(err)
				}
			}
			for ; u.now.Before(hard); u.now = u.now.Add(kind.idle / 2) {
				if err := u.use(); err != nil {
					t.Fatalf("%v before the hard deadline: %v", hard.Sub(u.now), err)
				}
			}
			u.now = hard.Add(-time.Millisecond)
			if err := u.use(); err != nil {
				t.Errorf("just before the hard deadline: %v", err)
			}
			u.now = hard
			if err := u.use(); !errors.Is(err, ErrCredentialInvalid) {
				t.Errorf("at the hard deadline: %v, want ErrCredentialInvalid", err)
			}
		})
	}
}

// deadSignIns are the ways a sign-in ends.
var deadSignIns = []struct {
	name string
	end  func(t *testing.T, u *usedSignIn)
}{
	{"revoked", func(t *testing.T, u *usedSignIn) {
		u.exec(t, "UPDATE credentials SET revoked_at = ? WHERE id = ?", u.now.UnixMilli(), u.id)
	}},
	{"of an older authentication generation", func(t *testing.T, u *usedSignIn) {
		u.exec(t, "UPDATE principals SET auth_generation = auth_generation + 1 WHERE id = ?", u.principal)
	}},
	{"past its hard deadline", func(t *testing.T, u *usedSignIn) {
		u.exec(t, "UPDATE credentials SET expires_at = ? WHERE id = ?", u.now.UnixMilli(), u.id)
	}},
	{"past its idle deadline", func(t *testing.T, u *usedSignIn) {
		u.exec(t, "UPDATE credentials SET created_at = ? - idle_ms, last_used_at = ? - idle_ms WHERE id = ?", u.now.UnixMilli(), u.now.UnixMilli(), u.id)
	}},
}

func (u *usedSignIn) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := u.s.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// TestUseRevivesNothing: a renewal that is due does nothing for a sign-in
// that has ended, whether it had ended before the request or ends between the
// read that finds the renewal due and the write.
func TestUseRevivesNothing(t *testing.T) {
	for _, kind := range usedSignIns {
		for _, dead := range deadSignIns {
			for _, during := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/during the request %v", kind.name, dead.name, during), func(t *testing.T) {
					u := newUsedSignIn(t, kind.make)
					u.now = u.created.Add(kind.step)
					var before time.Time
					end := func() { dead.end(t, u); before = u.recorded(t) }
					if during {
						u.onRead(t, u.now, end)
						// The request may be answered: it resolved while the
						// sign-in was live.
						_ = u.use()
					} else {
						end()
						// The write's own condition, with no resolve before it.
						if !kind.kept && !strings.Contains(dead.name, "generation") {
							u.s.NoteGuestUse(context.Background(), u.id)
						}
					}
					if err := u.use(); !errors.Is(err, ErrCredentialInvalid) {
						t.Errorf("the next request = %v, want ErrCredentialInvalid", err)
					}
					// NoteGuestUse does not look at the generation, which
					// refuses the sign-in whatever its idle deadline.
					if moves := during && !kind.kept && strings.Contains(dead.name, "generation"); !moves && !u.recorded(t).Equal(before) {
						t.Errorf("the idle deadline of an ended sign-in moved by %v", u.recorded(t).Sub(before))
					}
					if n := u.renewalAudits(t); n != 0 {
						t.Errorf("%d renewals audited, want none", n)
					}
				})
			}
		}
	}
}

// TestKeptRenewalRefusedAsBusy: a kept sign-in whose renewal is refused
// because others are writing answers the request only if it is still live
// after the wait, at the deadlines it already had, and with the rights and
// the proof its operator has then. Any other failure still fails the request.
func TestKeptRenewalRefusedAsBusy(t *testing.T) {
	keep := KeepSignIn{Client: schema.SignInClientDesktop, Device: "Desk"}
	const idle = 14 * 24 * time.Hour
	refusals := []struct {
		name string
		// refuse makes the next write fail.
		refuse func(t *testing.T, u *usedSignIn)
		busy   bool
	}{
		{"by the line", func(t *testing.T, u *usedSignIn) {
			done, err := u.s.takeWriteTurn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(done)
			u.s.writeTurnWait = time.Millisecond
		}, true},
		{"by SQLite", func(t *testing.T, u *usedSignIn) {
			// Another writer that is not in this store's line.
			u.exec(t, "PRAGMA busy_timeout = 1")
			var path string
			if err := u.s.db.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path); err != nil {
				t.Fatal(err)
			}
			other, err := Open(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = other.Close() })
			t.Cleanup((&txStore{Store: other}).holdTurn(t))
		}, true},
		{"by a broken database", func(t *testing.T, u *usedSignIn) {
			u.exec(t, `CREATE TRIGGER broken BEFORE UPDATE OF last_used_at ON credentials BEGIN SELECT RAISE(ABORT, 'broken'); END`)
		}, false},
	}
	for _, r := range refusals {
		for _, tt := range []struct {
			name string
			// use is when the request comes, after the sign-in; later is what
			// the clock says once the write was refused.
			use, later time.Duration
			end        func(t *testing.T, u *usedSignIn)
			live       bool
			// reduced says that end took the operator's rights and proof.
			reduced bool
		}{
			{"still live", time.Hour, time.Hour, nil, true, false},
			{"with the daily audit due", 25 * time.Hour, 25 * time.Hour, nil, true, false},
			{"just before the idle deadline after the wait", idle - 2*time.Millisecond, idle - time.Millisecond, nil, true, false},
			{"idle since the read", idle - time.Millisecond, idle, nil, false, false},
			{"revoked since the read", time.Hour, time.Hour, deadSignIns[0].end, false, false},
			{"superseded since the read", time.Hour, time.Hour, deadSignIns[1].end, false, false},
			{"hard deadline reached since the read", time.Hour, time.Hour, deadSignIns[2].end, false, false},
			{"principal disabled since the read", time.Hour, time.Hour, func(t *testing.T, u *usedSignIn) {
				u.exec(t, "UPDATE principals SET disabled_at = ? WHERE id = ?", u.now.UnixMilli(), u.principal)
			}, false, false},
			{"owner mark and recent proof removed since the read", time.Hour, time.Hour, func(t *testing.T, u *usedSignIn) {
				u.exec(t, "UPDATE principals SET owner = 0, may_invite = 0, voice_allowed = 0 WHERE id = ?", u.principal)
				u.exec(t, "UPDATE credentials SET recent_auth_until = NULL WHERE id = ?", u.id)
			}, true, true},
		} {
			t.Run(r.name+"/"+tt.name, func(t *testing.T) {
				u := newUsedSignIn(t, makeOperatorUsed(keep, 0))
				// One connection, so that the pragma below is on the one used.
				u.s.db.SetMaxOpenConns(1)
				u.now = u.created.Add(tt.use)
				u.exec(t, "UPDATE principals SET owner = 1, may_invite = 1, voice_allowed = 1 WHERE id = ?", u.principal)
				u.exec(t, "UPDATE credentials SET recent_auth_until = ? WHERE id = ?", u.now.Add(10*time.Minute).UnixMilli(), u.id)
				if tt.end != nil {
					// The sign-in ends after the request has read it and before
					// the writes are held up.
					u.onRead(t, u.created.Add(tt.later), func() { tt.end(t, u); r.refuse(t, u) })
				} else {
					u.onRead(t, u.created.Add(tt.later), func() { r.refuse(t, u) })
				}
				logs := captureLogs(t)
				p, cred, err := u.s.ResolveRequestCredential(context.Background(), u.token)
				switch {
				case !r.busy && tt.live:
					if err == nil || errors.Is(err, ErrCredentialInvalid) || !strings.Contains(err.Error(), "broken") || cred.ID != 0 {
						t.Errorf("resolve = %+v, %v; want the database's error", cred, err)
					}
				case !r.busy:
					// Nothing is written for a sign-in that ended, so the
					// broken write is not reached; TestUseRevivesNothing.
				case tt.live:
					if err != nil || cred.ID != u.id || !cred.Kept {
						t.Errorf("resolve = %+v, %v; want the request answered", cred, err)
					}
					if has := !tt.reduced; p.Owner != has || p.MayInvite != has || p.VoiceAllowed != has || (cred.RecentAuthUntil != nil) != has {
						t.Errorf("owner %v, may invite %v, voice %v, recent proof %v; want each %v, as after the wait",
							p.Owner, p.MayInvite, p.VoiceAllowed, cred.RecentAuthUntil, has)
					}
				default:
					if !errors.Is(err, ErrCredentialInvalid) || cred.ID != 0 {
						t.Errorf("resolve = %+v, %v; want ErrCredentialInvalid", cred, err)
					}
				}
				want := 0
				if r.busy {
					want = 1
				}
				if got := strings.Count(logs.String(), "\n"); got != want || strings.Contains(logs.String(), u.token) {
					t.Errorf("%d lines logged, want %d and no token:\n%s", got, want, logs)
				}
				if got := u.recorded(t); !got.Equal(u.created) {
					t.Errorf("the idle deadline moved by %v without a renewal", got.Sub(u.created))
				}
				if n := u.renewalAudits(t); n != 0 {
					t.Errorf("%d renewals audited, want none", n)
				}
			})
		}
	}
}

// TestRacingUses: requests that all find a renewal due are all answered; the
// clock ends at the use, and the day's audit is written once.
func TestRacingUses(t *testing.T) {
	for _, kind := range usedSignIns {
		t.Run(kind.name, func(t *testing.T) {
			u := newUsedSignIn(t, kind.make)
			at, audits := kind.step, 0
			if kind.kept && kind.idle > 24*time.Hour {
				at, audits = 24*time.Hour, 1
			}
			u.now = u.created.Add(at)
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					if err := u.use(); err != nil {
						t.Errorf("a racing request: %v", err)
					}
				})
			}
			wg.Wait()
			if got := u.recorded(t); !got.Equal(u.now) {
				t.Errorf("recorded use %v, want %v", got.Sub(u.created), at)
			}
			if n := u.renewalAudits(t); n != audits {
				t.Errorf("%d renewals audited, want %d", n, audits)
			}
		})
	}
}
