package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
)

// The hash pools under a cell host (design 10-p2-cells.md §10.4.3, issue
// #3284): one host pool of each kind, shared by every Server over the host,
// each Server's work charged to its Config.ShareKey. The single-mode pools
// are pinned, unchanged, by password_test.go and TestHostServicesNilIsTodaysBudgets.

// fillHostShare holds running slots of hp's host pool under hp's key and
// fills queued places of its queue, until the test ends. The slots are held
// by work that blocks until released, as a hash in progress would.
func fillHostShare(t *testing.T, hp *hashPool, running, queued int) {
	t.Helper()
	gate := make(chan struct{})
	var started, done sync.WaitGroup
	for i := 0; i < running; i++ {
		started.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			if err := hp.do(context.Background(), func() { started.Done(); <-gate }); err != nil {
				t.Errorf("holding a slot: %v", err)
				started.Done()
			}
		}()
	}
	started.Wait()
	for i := 0; i < queued; i++ {
		done.Add(1)
		go func() {
			defer done.Done()
			_ = hp.do(context.Background(), func() {})
		}()
	}
	waitFor(t, "the key's queue to fill", func() bool {
		return hp.host.Usage(hp.key)[0].Waiting == queued
	})
	t.Cleanup(func() { close(gate); done.Wait() })
}

// Every Server over one host draws on the host's two pools, at one
// Server's figures, each under its own key.
func TestHostHashPoolsShared(t *testing.T) {
	host := NewHostServices()
	a := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: host, ShareKey: fairshare.Community("alpha")})
	b := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: host, ShareKey: fairshare.Community("bravo")})
	tests := []struct {
		name   string
		a, b   *hashPool
		shared *fairshare.Pool
	}{
		{"anonymous", a.passwords.anonymous, b.passwords.anonymous, host.passwords.anonymous},
		{"authenticated", a.passwords.authenticated, b.passwords.authenticated, host.passwords.authenticated},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.a.host != tc.shared || tc.b.host != tc.shared {
				t.Fatal("a Server over the host does not use the host's pool")
			}
			if tc.a.key != fairshare.Community("alpha") || tc.b.key != fairshare.Community("bravo") {
				t.Errorf("keys = %v and %v, want each Server's own", tc.a.key, tc.b.key)
			}
			if tc.shared.Running() != hashPoolRunning || tc.shared.Queued() != hashPoolQueued || tc.shared.MaxWait() != hashPoolMaxWait {
				t.Errorf("host pool = %d running, %d queued, %v; want %d, %d, %v", tc.shared.Running(), tc.shared.Queued(), tc.shared.MaxWait(),
					hashPoolRunning, hashPoolQueued, hashPoolMaxWait)
			}
		})
	}
	if host.passwords.anonymous == host.passwords.authenticated {
		t.Error("the host's anonymous and authenticated pools are one pool (review F3)")
	}
}

// With one key on a host, the pool is today's: 2 running, 8 queued, the
// next refused at once with errHashPoolBusy, before any Argon2 work (the
// passwords.hashes counter does not move).
func TestHostHashPoolOneKeyIsToday(t *testing.T) {
	host := NewHostServices()
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: host, ShareKey: fairshare.Community("alpha")})
	pw := srv.passwords
	fillHostShare(t, pw.anonymous, hashPoolRunning, hashPoolQueued)
	hashed := pw.hashes.Load()
	start := time.Now()
	if _, err := pw.hashIn(context.Background(), pw.anonymous, "a request past the queue"); !errors.Is(err, errHashPoolBusy) {
		t.Fatalf("a request past the queue = %v, want errHashPoolBusy", err)
	}
	if _, err := pw.verifyIn(context.Background(), pw.anonymous, "", "a sign-in past the queue"); !errors.Is(err, errHashPoolBusy) {
		t.Fatalf("a verification past the queue = %v, want errHashPoolBusy", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("the refusals took %v, want at once", d)
	}
	if n := pw.hashes.Load(); n != hashed {
		t.Errorf("%d hashes ran for refused requests; the refusal must come before any Argon2 work", n-hashed)
	}
	// The authenticated pool is separate (review F3), on the host too.
	if _, err := pw.hashIn(context.Background(), pw.authenticated, "an operator re-authenticating"); err != nil {
		t.Errorf("the authenticated pool during the anonymous flood: %v", err)
	}
}

// The key is not the cell: one Server's pool used under a second key (as P3
// may charge an instance sign-in elsewhere, decision Q10) gets a share of
// its own, which the first key's flood does not take.
func TestHostHashPoolTwoKeysInOneCell(t *testing.T) {
	host := NewHostServices()
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: host, ShareKey: fairshare.Community("alpha")})
	own := srv.passwords.anonymous
	other := newHostHashPool("anonymous", own.host, fairshare.Unattributed())
	// The other key has been active within W, so alpha's share is one
	// slot and its queue four.
	if err := other.do(context.Background(), func() {}); err != nil {
		t.Fatal(err)
	}
	fillHostShare(t, own, 1, 4)
	if err := own.do(context.Background(), func() { t.Error("alpha's excess ran") }); !errors.Is(err, errHashPoolBusy) {
		t.Errorf("alpha past its queue = %v, want errHashPoolBusy", err)
	}
	done := make(chan error, 1)
	go func() { done <- other.do(context.Background(), func() {}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the other key during alpha's flood: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the other key waited on alpha's flood")
	}
}

// A Server over a host without a share key does not start: its work would
// be charged to no community (fail closed). Its pools refuse the zero key
// too, without hashing.
func TestHostWithoutShareKeyRefused(t *testing.T) {
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: NewHostServices()})
	if err := srv.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "ShareKey") {
		t.Errorf("Run = %v, want a refusal naming ShareKey", err)
	}
	hashed := srv.passwords.hashes.Load()
	if _, err := srv.passwords.hashIn(context.Background(), srv.passwords.anonymous, "no key"); !errors.Is(err, errHashPoolBusy) {
		t.Errorf("hashing under the zero key = %v, want errHashPoolBusy", err)
	}
	if srv.passwords.hashes.Load() != hashed {
		t.Error("a hash ran under the zero key")
	}
}
