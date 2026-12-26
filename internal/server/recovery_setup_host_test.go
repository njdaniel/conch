package server

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/pkg/schema"
)

// The password-recovery per-server cap and the setup total under a cell host
// (design 10-p2-cells.md §10.4.6, issue #3312): each is one host
// fairshare.Rate, charged under the cell's Config.ShareKey, so N cells never
// multiply it and one community's flood takes only its share. With
// Config.Host nil each Server keeps today's buckets, figures and Retry-After.

// limitTake is one call of a limiter under test: what it answered.
type limitTake struct {
	name  string
	ok    bool
	retry time.Duration
}

func (g limitTake) String() string { return fmt.Sprintf("(%s, %v, %v)", g.name, g.ok, g.retry) }

// recoveryTake asks s's recovery limiter for name and the per-server cap.
func recoveryTake(s *Server, name string, now time.Time) limitTake {
	l, ok, retry := s.recoveryLimits.takeNameAndServer(name, now)
	return limitTake{l.name, ok, retry}
}

// setupTake asks s's setup limiter for addr.
func setupTake(s *Server, addr netip.Addr, now time.Time) limitTake {
	l, ok, retry := s.setupLimits.take(addr, now)
	return limitTake{l.name, ok, retry}
}

// addrN is a distinct IPv4 address for each n.
func addrN(n int) netip.Addr {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], 10<<24|uint32(n)&0xffffff) //nolint:gosec // n is a small test index
	return netip.AddrFrom4(b)
}

// Single mode keeps today's limits, figure for figure and Retry-After for
// Retry-After, and reaches no host budget.
func TestRecoverySetupLimitsSingleMode(t *testing.T) {
	now := time.Now()
	for _, tt := range []struct {
		label string
		takes func(s *Server) []limitTake
		// grants is how many takes are granted before the refusal.
		grants int
		refuse limitTake
	}{
		{"recovery per server: 20 at once, then 3s", func(s *Server) []limitTake {
			var got []limitTake
			for i := range 21 {
				got = append(got, recoveryTake(s, fmt.Sprint("name-", i), now))
			}
			return got
		}, 20, limitTake{"recovery_per_server", false, 3 * time.Second}},
		{"recovery per name: 3 an hour, then 20m", func(s *Server) []limitTake {
			var got []limitTake
			for range 4 {
				got = append(got, recoveryTake(s, "alice", now))
			}
			return got
		}, 3, limitTake{"recovery_per_name", false, 20 * time.Minute}},
		{"recovery per address: 10 in 10m, then 1m", func(s *Server) []limitTake {
			var got []limitTake
			for range 11 {
				ok, retry := s.recoveryLimits.takeAddress(addrN(1), now)
				got = append(got, limitTake{"recovery_per_address", ok, retry})
			}
			return got
		}, 10, limitTake{"recovery_per_address", false, time.Minute}},
		{"setup per address: 10 in 10m, then 1m", func(s *Server) []limitTake {
			var got []limitTake
			for range 11 {
				got = append(got, setupTake(s, addrN(1), now))
			}
			return got
		}, 10, limitTake{"setup_redeem_per_address", false, time.Minute}},
	} {
		t.Run(tt.label, func(t *testing.T) {
			s := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
			got := tt.takes(s)
			for i, g := range got[:tt.grants] {
				if !g.ok || g.retry != 0 {
					t.Fatalf("take %d = %v, want granted", i, g)
				}
			}
			if g := got[tt.grants]; g != tt.refuse {
				t.Errorf("past the limit = %v, want %v", g, tt.refuse)
			}
		})
	}
	t.Run("no host budget and no setup total", func(t *testing.T) {
		s := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
		if s.cfg.Host.recoveryRate() != nil || s.recoveryLimits.host != nil {
			t.Error("a single-mode Server's recovery cap draws on a host rate")
		}
		if s.cfg.Host.setupRate() != nil || s.setupLimits.host != nil {
			t.Error("a single-mode Server's setup limit draws on a host rate")
		}
		for i := range 200 {
			if g := setupTake(s, addrN(i), now); !g.ok {
				t.Fatalf("setup try %d from its own address = %v; single mode has no setup total", i, g)
			}
		}
	})
	t.Run("a name refused by the per-server cap keeps its try", func(t *testing.T) {
		s := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
		for i := range 20 {
			recoveryTake(s, fmt.Sprint("name-", i), now)
		}
		for range 3 {
			if g := recoveryTake(s, "alice", now); g.name != "recovery_per_server" || g.ok {
				t.Fatalf("over the cap = %v, want recovery_per_server refused", g)
			}
		}
		// An hour on, the cap is full again and alice still has her three.
		later := now.Add(time.Hour)
		for i := range 3 {
			if g := recoveryTake(s, "alice", later); !g.ok {
				t.Errorf("alice's try %d after the cap's refusals = %v, want granted", i, g)
			}
		}
	})
}

// Under a host, one community alone answers exactly as a single-mode Server:
// the same grants and the same Retry-After.
func TestRecoverySetupLimitsOneCellIsSingleMode(t *testing.T) {
	_, cells := hostCells(t, 1)
	single := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
	if cells[0].recoveryLimits.host == nil || cells[0].setupLimits.host == nil {
		t.Fatal("a cell does not draw on the host's recovery and setup rates")
	}
	now := time.Now()
	for i := range 25 {
		at := now.Add(time.Duration(i) * 700 * time.Millisecond)
		name := fmt.Sprint("name-", i)
		if h, s := recoveryTake(cells[0], name, at), recoveryTake(single, name, at); h != s {
			t.Errorf("recovery %d: host %v, single %v", i, h, s)
		}
	}
	// The setup total is a host's alone; past the per-address limit both
	// answer the same.
	for i := range 11 {
		if h, s := setupTake(cells[0], addrN(1), now), setupTake(single, addrN(1), now); h != s {
			t.Errorf("setup %d: host %v, single %v", i, h, s)
		}
	}
}

// One community floods first; the other still gets its share, and the host
// total never grows with the cells.
func TestRecoverySetupLimitsFairShare(t *testing.T) {
	for _, tt := range []struct {
		label string
		take  func(s *Server, n int, now time.Time) limitTake
		host  string
	}{
		{"recovery per server", func(s *Server, n int, now time.Time) limitTake {
			return recoveryTake(s, fmt.Sprint("name-", n), now)
		}, "recovery_per_server"},
		{"setup total", func(s *Server, n int, now time.Time) limitTake {
			return setupTake(s, addrN(n), now)
		}, "setup_redeem_per_server"},
	} {
		t.Run(tt.label, func(t *testing.T) {
			_, cells := hostCells(t, 2)
			alpha, bravo := cells[0], cells[1]
			start := time.Now()
			n := 0
			next := func() int { n++; return n }
			// Alpha floods first: alone, it may take the host's 20.
			flood := 0
			for range 100 {
				if tt.take(alpha, next(), start).ok {
					flood++
				}
			}
			if flood != 20 {
				t.Fatalf("alpha alone took %d at once, want the host's 20", flood)
			}
			if g := tt.take(bravo, next(), start); g.ok || g.name != tt.host || g.retry != 3*time.Second {
				t.Errorf("bravo during the drained burst = %v, want %s refused, 3s", g, tt.host)
			}
			// For a minute alpha keeps flooding and bravo asks once a
			// second. Alpha has overdrawn its share of ceil(20 / 2) = 10,
			// so the refill is bravo's.
			alphaGot, bravoGot := 0, 0
			for s := 1; s <= 60; s++ {
				at := start.Add(time.Duration(s) * time.Second)
				for range 5 {
					if tt.take(alpha, next(), at).ok {
						alphaGot++
					}
				}
				if tt.take(bravo, next(), at).ok {
					bravoGot++
				}
			}
			if bravoGot < 10 {
				t.Errorf("bravo got %d in the minute of alpha's flood, want at least its share of 10", bravoGot)
			}
			if total := flood + alphaGot + bravoGot; total > 40 {
				t.Errorf("%d granted across the host in a minute and its burst, want at most 20 + 20", total)
			}
		})
	}
}

// Over a host with no share key every take is refused (fail closed), and the
// name's or address's try is given back.
func TestRecoverySetupLimitsZeroKeyRefused(t *testing.T) {
	s := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: NewHostServices()})
	now := time.Now()
	for range 5 {
		if g := recoveryTake(s, "alice", now); g.ok || g.name != "recovery_per_server" {
			t.Fatalf("recovery under the zero key = %v, want recovery_per_server refused", g)
		}
		if g := setupTake(s, addrN(1), now); g.ok || g.name != "setup_redeem_per_server" {
			t.Fatalf("setup under the zero key = %v, want setup_redeem_per_server refused", g)
		}
	}
	// Five refusals spent neither alice's three nor the address's ten.
	if b := s.recoveryLimits.names.buckets["alice"]; b == nil || b.level(recoveryPerName, now) != 0 {
		t.Error("the zero key's refusals spent alice's tries")
	}
	if b := s.setupLimits.byAddr.buckets[limitKey(addrN(1))]; b == nil || b.level(s.setupLimits.limit, now) != 0 {
		t.Error("the zero key's refusals spent the address's tries")
	}
}

// Over the HTTP routes, a community refused because another drained the
// host's budget gets today's 429, byte for byte, whether the name exists or
// not: the refusal names no account.
func TestRecoverySetupLimitsRefusalRevealsNothing(t *testing.T) {
	host := NewHostServices()
	alpha := newLoginFixture(t, Config{Host: host, ShareKey: fairshare.Community("alpha")})
	bravo := newLoginFixture(t, Config{Host: host, ShareKey: fairshare.Community("bravo")})
	single := newLoginFixture(t, Config{})
	now := bravo.srv.now()
	for i := range 20 {
		if g := recoveryTake(alpha.srv, fmt.Sprint("flood-", i), now); !g.ok {
			t.Fatalf("alpha's take %d = %v", i, g)
		}
		if g := setupTake(alpha.srv, addrN(i), now); !g.ok {
			t.Fatalf("alpha's setup %d = %v", i, g)
		}
	}
	for i := range 20 {
		recoveryTake(single.srv, fmt.Sprint("flood-", i), single.srv.now())
	}
	const want = `{"code":"rate_limited","message":"rate limit exceeded; retry in 3 seconds","retry_after_seconds":3}` + "\n"
	answer := func(f *loginFixture, name string) (string, string) {
		rec := submitRecovery(t, f.inviteFixture, name, "192.0.2.9:1000")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("recovery for %q = %d %s, want 429", name, rec.Code, rec.Body)
		}
		return rec.Body.String(), rec.Header().Get("Retry-After")
	}
	singleBody, singleRetry := answer(single, "alice")
	if singleBody != want || singleRetry != "3" {
		t.Errorf("single mode's refusal = %q, Retry-After %q; want %q, 3", singleBody, singleRetry, want)
	}
	for _, name := range []string{"alice", "ALICE", "no-such-account"} {
		body, retry := answer(bravo, name)
		if body != singleBody || retry != singleRetry {
			t.Errorf("bravo's refusal for %q = %q, Retry-After %q; want single mode's %q, %q", name, body, retry, singleBody, singleRetry)
		}
	}
	// Setup: a token that would work and one that does not get the same
	// refusal.
	good := inviteJSON(t, schema.RedeemSetupTokenRequestV1{Token: (&operatorFixture{bravo}).hostSetupToken(t, bravo.root.ID)})
	bad := inviteJSON(t, schema.RedeemSetupTokenRequestV1{Token: schema.SetupTokenPrefix + "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"})
	for _, body := range []string{good, bad} {
		rec := bravo.send(t, http.MethodPost, "/v1/setup/redeem", "", body, "192.0.2.9:1000")
		if rec.Code != http.StatusTooManyRequests || rec.Body.String() != want || rec.Header().Get("Retry-After") != "3" {
			t.Errorf("bravo's setup during alpha's flood = %d %q, Retry-After %q; want 429 %q, 3",
				rec.Code, rec.Body, rec.Header().Get("Retry-After"), want)
		}
	}
}

// A flood of addresses and names under a host keeps each cell's buckets
// within today's bounds: the host rate holds a bucket per community only.
func TestRecoverySetupLimitsMemoryBounded(t *testing.T) {
	_, cells := hostCells(t, 2)
	now := time.Now()
	limit := maxInviteLimitKeys + maxInviteOverflowKeys
	for i := range limit + 500 {
		setupTake(cells[0], addrN(i), now)
		recoveryTake(cells[0], fmt.Sprint("name-", i), now)
	}
	if n := len(cells[0].setupLimits.byAddr.buckets); n > limit {
		t.Errorf("%d setup address buckets, want at most %d", n, limit)
	}
	if n := len(cells[0].recoveryLimits.names.buckets); n > limit {
		t.Errorf("%d recovery name buckets, want at most %d", n, limit)
	}
}
