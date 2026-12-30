package store

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// holdWriteLock takes SQLite's write lock on a connection of its own and
// returns the function that gives it back.
func holdWriteLock(t *testing.T, s *Store) (release func()) {
	t.Helper()
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
				t.Error(err)
			}
			_ = conn.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// The current-call read takes no write lock while the held call needs no
// server event, and falls back to the lock, committing the event, when it
// does (issue #2917).
func TestCurrentPrivateCallReadsWithoutTheWriteLock(t *testing.T) {
	for _, tt := range []struct {
		name string
		// setup puts the fixture in the state read and returns the call.
		setup func(f *privateCallFixture) schema.PrivateCallV1
		// reader is who reads.
		reader func(f *privateCallFixture) PrivateCallActor
		// wantCall is whether the read shows the call.
		wantCall bool
		// needsLock is whether the read must wait for the write lock: the
		// call is owed a server event.
		needsLock bool
		// wantStored is the stored state after the read, when the lock was
		// given back.
		wantStored schema.PrivateCallState
	}{
		{
			name:       "ringing call, callee",
			setup:      func(f *privateCallFixture) schema.PrivateCallV1 { return f.invite(1, f.a, "invite").Call },
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.b },
			wantCall:   true,
			wantStored: schema.PrivateCallStateRinging,
		},
		{
			name:       "ringing call, caller",
			setup:      func(f *privateCallFixture) schema.PrivateCallV1 { return f.invite(1, f.a, "invite").Call },
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.a },
			wantCall:   true,
			wantStored: schema.PrivateCallStateRinging,
		},
		{
			name:       "ringing call, not a party",
			setup:      func(f *privateCallFixture) schema.PrivateCallV1 { return f.invite(1, f.a, "invite").Call },
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.c },
			wantStored: schema.PrivateCallStateRinging,
		},
		{
			name: "accepted call",
			setup: func(f *privateCallFixture) schema.PrivateCallV1 {
				return f.act(f.invite(1, f.a, "invite").Call, f.b, schema.PrivateCallEventAccept, "accept").Call
			},
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.a },
			wantCall:   true,
			wantStored: schema.PrivateCallStateAccepted,
		},
		{
			name: "ended call",
			setup: func(f *privateCallFixture) schema.PrivateCallV1 {
				return f.act(f.invite(1, f.a, "invite").Call, f.a, schema.PrivateCallEventCancel, "cancel").Call
			},
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.b },
			wantStored: schema.PrivateCallStateCancelled,
		},
		{
			name: "ring deadline passed",
			setup: func(f *privateCallFixture) schema.PrivateCallV1 {
				c := f.invite(1, f.a, "invite").Call
				f.now = c.RingDeadline.Time()
				return c
			},
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.b },
			needsLock:  true,
			wantStored: schema.PrivateCallStateMissed,
		},
		{
			// The contact rules still allow the call (a visibility change does
			// not end it), but the reader may no longer know the other person.
			name: "members hidden, no channel shared",
			setup: func(f *privateCallFixture) schema.PrivateCallV1 {
				c := f.invite(1, f.a, "invite").Call
				(&dmFixture{s: f.s, now: f.now}).hideMembers(f.t)
				return c
			},
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.b },
			wantStored: schema.PrivateCallStateRinging,
		},
		{
			name: "members hidden, a channel shared",
			setup: func(f *privateCallFixture) schema.PrivateCallV1 {
				c := f.invite(1, f.a, "invite").Call
				dm := &dmFixture{s: f.s, now: f.now}
				dm.hideMembers(f.t)
				dm.shareChannel(f.t, "lounge", Principal{ID: f.a.PrincipalID}, Principal{ID: f.b.PrincipalID})
				return c
			},
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.b },
			wantCall:   true,
			wantStored: schema.PrivateCallStateRinging,
		},
		{
			name: "access lost",
			setup: func(f *privateCallFixture) schema.PrivateCallV1 {
				c := f.invite(1, f.a, "invite").Call
				// Written raw, as a restore or another path might leave it:
				// the store's own block would already end the call.
				if _, err := f.s.db.Exec("INSERT INTO blocks VALUES (?, ?, ?)",
					f.b.PrincipalID, f.a.PrincipalID, f.now.UnixMilli()); err != nil {
					f.t.Fatal(err)
				}
				return c
			},
			reader:     func(f *privateCallFixture) PrivateCallActor { return f.a },
			needsLock:  true,
			wantStored: schema.PrivateCallStateCancelled,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPrivateCallFixture(t, openTestStore(t))
			call := tt.setup(f)
			reader := tt.reader(f)
			release := holdWriteLock(t, f.s)

			// A read that needs no event answers while another holds the
			// lock. One that does waits: the lock is given back a moment
			// later, and the read must not answer before that.
			var released atomic.Bool
			if tt.needsLock {
				go func() {
					time.Sleep(200 * time.Millisecond)
					released.Store(true)
					release()
				}()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			out, err := f.s.CurrentPrivateCall(ctx, reader, f.clock)
			cancel()
			if err != nil {
				t.Fatalf("read with another holding the write lock: %v", err)
			}
			if released.Load() != tt.needsLock {
				t.Fatalf("read answered with the lock released = %v, want %v", released.Load(), tt.needsLock)
			}
			release()
			if got := out.Call != nil; got != tt.wantCall {
				t.Fatalf("call shown = %v (%+v), want %v", got, out.Call, tt.wantCall)
			}
			if out.Call != nil {
				if out.Call.ID != call.ID || out.Call.State != tt.wantStored {
					t.Fatalf("call = %s %s, want %s %s", out.Call.ID, out.Call.State, call.ID, tt.wantStored)
				}
				if err := out.Call.Validate(); err != nil {
					t.Fatal(err)
				}
			}
			if !out.TakenAt.Time().Equal(f.now) {
				t.Errorf("taken at %v, want %v", out.TakenAt.Time(), f.now)
			}
			if got := f.stored(call.ID).State; got != tt.wantStored {
				t.Fatalf("stored state = %s, want %s", got, tt.wantStored)
			}
		})
	}
}

// committedRevision is one revision of a call, as committed.
type committedRevision struct {
	id       string
	revision int64
}

// Reads that race call transitions see only committed revisions, whole, of a
// call the reader is a party to (issue #2917). Run with -race.
func TestCurrentPrivateCallConsistentUnderConcurrentTransitions(t *testing.T) {
	f := newPrivateCallFixture(t, openTestStore(t))
	const cycles = 40

	var mu sync.Mutex
	committed := make(map[committedRevision]schema.PrivateCallState)
	commit := func(r PrivateCallResult) {
		mu.Lock()
		defer mu.Unlock()
		committed[committedRevision{r.Call.ID, r.Call.Revision}] = r.Call.State
	}

	readers := []struct {
		name  string
		actor PrivateCallActor
		party bool
	}{
		{"caller", f.a, true},
		{"callee", f.b, true},
		{"callee's other credential", f.b2, true},
		{"not a party", f.c, false},
	}
	seen := make([][]schema.PrivateCallV1, len(readers))
	stop := make(chan struct{})
	var readersDone sync.WaitGroup
	for i, r := range readers {
		readersDone.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				out, err := f.s.CurrentPrivateCall(context.Background(), r.actor, f.clock)
				if err != nil {
					t.Errorf("%s: read: %v", r.name, err)
					return
				}
				if out.Call != nil {
					seen[i] = append(seen[i], *out.Call)
				}
			}
		})
	}

	// The writer rings, answers and hangs up, so every cycle passes through
	// ringing, accepted and ended. Answered calls do not count against the
	// repeat limit.
	for i := range cycles {
		ring := f.invite(1, f.a, fmt.Sprintf("invite%d", i))
		if ring.Call.State != schema.PrivateCallStateRinging {
			t.Fatalf("cycle %d invite: %+v", i, ring)
		}
		commit(ring)
		accepted := f.act(ring.Call, f.b, schema.PrivateCallEventAccept, fmt.Sprintf("accept%d", i))
		commit(accepted)
		ended := f.act(accepted.Call, f.a, schema.PrivateCallEventHangup, fmt.Sprintf("hangup%d", i))
		if ended.Call.State != schema.PrivateCallStateEnded {
			t.Fatalf("cycle %d hangup: %+v", i, ended)
		}
		commit(ended)
	}
	close(stop)
	readersDone.Wait()

	for i, r := range readers {
		if !r.party && len(seen[i]) > 0 {
			t.Errorf("%s was shown %d calls, first %+v", r.name, len(seen[i]), seen[i][0])
			continue
		}
		for _, c := range seen[i] {
			if err := c.Validate(); err != nil {
				t.Errorf("%s: invalid call %+v: %v", r.name, c, err)
			}
			if c.CallerID != r.actor.PrincipalID && c.CalleeID != r.actor.PrincipalID {
				t.Errorf("%s: shown a call between %d and %d", r.name, c.CallerID, c.CalleeID)
			}
			if c.State.Terminal() {
				t.Errorf("%s: shown a finished call %s in %s", r.name, c.ID, c.State)
			}
			want, ok := committed[committedRevision{c.ID, c.Revision}]
			if !ok || want != c.State {
				t.Errorf("%s: shown %s revision %d in %s; committed %q", r.name, c.ID, c.Revision, c.State, want)
			}
		}
	}
	var observed int
	for i := range readers {
		observed += len(seen[i])
	}
	t.Logf("%d reads showed a live call", observed)
}
