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
		// limit is the host's total: its burst, and as many a minute.
		limit inviteLimit
	}{
		{"recovery per server", func(s *Server, n int, now time.Time) limitTake {
			return recoveryTake(s, fmt.Sprint("name-", n), now)
		}, recoveryPerServer},
		{"setup attempts", func(s *Server, n int, now time.Time) limitTake {
			return setupTake(s, addrN(n), now)
		}, setupPerServer},
	} {
		t.Run(tt.label, func(t *testing.T) {
			burst := tt.limit.burst
			share := burst / 2
			_, cells := hostCells(t, 2)
			alpha, bravo := cells[0], cells[1]
			start := time.Now()
			n := 0
			next := func() int { n++; return n }
			// Alpha floods first: alone, it may take the host's burst.
			flood := 0
			for range 5 * burst {
				if tt.take(alpha, next(), start).ok {
					flood++
				}
			}
			if flood != burst {
				t.Fatalf("alpha alone took %d at once, want the host's %d", flood, burst)
			}
			wait := max(tt.limit.window/time.Duration(burst), time.Second)
			if g := tt.take(bravo, next(), start); g.ok || g.name != tt.limit.name || g.retry != wait {
				t.Errorf("bravo during the drained burst = %v, want %s refused, %v", g, tt.limit.name, wait)
			}
			// For a minute both ask as often, more than the refill. Alpha
			// has overdrawn its share of half the burst, so the refill is
			// bravo's.
			alphaGot, bravoGot := 0, 0
			for s := 1; s <= 60; s++ {
				at := start.Add(time.Duration(s) * time.Second)
				for range 5 {
					if tt.take(alpha, next(), at).ok {
						alphaGot++
					}
				}
				for range 1 + burst/60 {
					if tt.take(bravo, next(), at).ok {
						bravoGot++
					}
				}
			}
			if bravoGot < share {
				t.Errorf("bravo got %d in the minute of alpha's flood, want at least its share of %d", bravoGot, share)
			}
			if total := flood + alphaGot + bravoGot; total > 2*burst {
				t.Errorf("%d granted across the host in a minute and its burst, want at most %d + %d", total, burst, burst)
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
	}
	for i := range setupPerServer.burst {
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
	const wantSetup = `{"code":"rate_limited","message":"rate limit exceeded; retry in 1 seconds","retry_after_seconds":1}` + "\n"
	for _, body := range []string{good, bad} {
		rec := bravo.send(t, http.MethodPost, "/v1/setup/redeem", "", body, "192.0.2.9:1000")
		if rec.Code != http.StatusTooManyRequests || rec.Body.String() != wantSetup || rec.Header().Get("Retry-After") != "1" {
			t.Errorf("bravo's setup during alpha's flood = %d %q, Retry-After %q; want 429 %q, 1",
				rec.Code, rec.Body, rec.Header().Get("Retry-After"), wantSetup)
		}
	}
}

// A flood of addresses and names under a host keeps the buckets within
// today's bounds, the host's own for all its cells together: the host rate
// holds a bucket per community only.
func TestRecoverySetupLimitsMemoryBounded(t *testing.T) {
	_, cells := hostCells(t, 2)
	now := time.Now()
	limit := maxInviteLimitKeys + maxInviteOverflowKeys
	for i := range limit + 500 {
		setupTake(cells[i%2], addrN(i), now)
		cells[i%2].recoveryLimits.takeAddress(addrN(i), now)
		recoveryTake(cells[0], fmt.Sprint("name-", i), now)
	}
	if n := len(cells[0].setupLimits.byAddr.buckets); n > limit {
		t.Errorf("%d setup address buckets, want at most %d", n, limit)
	}
	for name, set := range map[string]*addressBuckets{
		"address": cells[0].recoveryLimits.hostAddresses, "address burst": cells[0].recoveryLimits.hostBursts} {
		if n := len(set.buckets); n == 0 || n > limit {
			t.Errorf("%d recovery %s buckets, want at most %d", n, name, limit)
		}
	}
	if n := len(cells[0].recoveryLimits.names.buckets); n > limit {
		t.Errorf("%d recovery name buckets, want at most %d", n, limit)
	}
}

// recoveryAsk is the whole of a recovery request's limits: the address's,
// then the name's and the server's.
func recoveryAsk(s *Server, addr netip.Addr, name string, now time.Time) limitTake {
	if ok, retry := s.recoveryLimits.takeAddress(addr, now); !ok {
		return limitTake{recoveryPerAddress.name, false, retry}
	}
	return recoveryTake(s, name, now)
}

// Two addresses cannot use up any community's operator setup or recovery
// (issue #3420): however many communities the host has, and whichever of
// them the two try, over ten minutes, a third address gets through in
// the one they attack, all the while. The clock is the test's.
func TestTwoAddressesCannotUseUpSetupOrRecovery(t *testing.T) {
	routes := []struct {
		label string
		// others is how many honest requests other communities make in ten
		// seconds: they keep communities active, so the shares small.
		others int
		ask    func(s *Server, addr netip.Addr, n int, now time.Time) limitTake
	}{
		{"setup", 10, func(s *Server, addr netip.Addr, _ int, now time.Time) limitTake { return setupTake(s, addr, now) }},
		{"recovery", 1, func(s *Server, addr netip.Addr, n int, now time.Time) limitTake {
			return recoveryAsk(s, addr, fmt.Sprint("name-", n), now)
		}},
	}
	for _, rt := range routes {
		for _, communities := range []int{1, 2, 3, 4, 5, 6, 10, 20, 50} {
			// aim is where the two spend their tries: spread touches every
			// community first, which makes each share its smallest, and then
			// all go to the first; one goes for the first alone.
			for _, spread := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %d communities, spread %v", rt.label, communities, spread), func(t *testing.T) {
					host := NewHostServices()
					cells := make([]*Server, communities)
					for i := range cells {
						cfg := Config{Host: host, ShareKey: fairshare.Community(fmt.Sprint("c", i))}
						s := &Server{setupLimits: newSetupLimiter(cfg)}
						s.recoveryLimits.useHost(host, cfg.ShareKey)
						cells[i] = s
					}
					start, n, other := time.Now(), 0, 0
					for second := 0; second <= 600; second += 10 {
						now := start.Add(time.Duration(second) * time.Second)
						for range rt.others {
							n++
							other++
							rt.ask(cells[min(1, communities-1)+other%max(1, communities-1)], addrN(1000+n), n, now)
						}
						for try := range 100 {
							target := cells[0]
							if spread && try < 2*communities {
								target = cells[communities-1-try/2%communities]
							}
							n++
							rt.ask(target, addrN(1+try%2), n, now)
						}
						// Those who need the attacked community, two a minute,
						// each from an address of their own.
						if second%30 != 0 {
							continue
						}
						n++
						if g := rt.ask(cells[0], addrN(1000+n), n, now); !g.ok {
							t.Fatalf("%d s in, a third address is refused: %v", second, g)
						}
					}
				})
			}
		}
	}
}

// Under a host an address has one allowance for setup and one for recovery,
// whichever communities it tries, and an IPv6 /64 is one address.
func TestAddressLimitsCountAcrossTheHost(t *testing.T) {
	v6 := func(i int) netip.Addr { return netip.MustParseAddr(fmt.Sprintf("2001:db8:0:1::%x", i+1)) }
	for _, tt := range []struct {
		label string
		addr  func(i int) netip.Addr
	}{
		{"one IPv4 address", func(int) netip.Addr { return addrN(1) }},
		{"one IPv6 /64", v6},
	} {
		t.Run(tt.label, func(t *testing.T) {
			_, cells := hostCells(t, 3)
			now := time.Now()
			setups, bursts := 0, 0
			for i := range 30 {
				if setupTake(cells[i%3], tt.addr(i), now).ok {
					setups++
				}
				if ok, _ := cells[i%3].recoveryLimits.takeAddress(tt.addr(i), now); ok {
					bursts++
				}
			}
			if setups != 10 || bursts != 3 {
				t.Errorf("across three communities at once: %d setups and %d recoveries, want 10 and 3", setups, bursts)
			}
			// Spread out, the ten in ten minutes are the host's too; the
			// burst a refusal by the ten took is given back.
			total := bursts
			for minute := 1; minute < 10; minute++ {
				for i := range 9 {
					if ok, _ := cells[i%3].recoveryLimits.takeAddress(tt.addr(i), now.Add(time.Duration(minute)*time.Minute)); ok {
						total++
					}
				}
			}
			if total > 19 { // ten, and what refills in nine minutes
				t.Errorf("%d recoveries in ten minutes from one address, want at most 19", total)
			}
			if g := setupTake(cells[0], netip.MustParseAddr("2001:db8:0:2::1"), now); !g.ok {
				t.Errorf("the next /64's setup = %v, want granted", g)
			}
		})
	}
}

// A refused setup token gives the community's share of the redemptions back,
// and never the try: the address's and the community's attempts stay spent,
// so refunds buy no guesses. The address is the client's behind a trusted
// proxy.
func TestRefusedSetupTokenGivesItsShareBack(t *testing.T) {
	host := NewHostServices()
	proxies := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	alpha := newLoginFixture(t, Config{Host: host, ShareKey: fairshare.Community("alpha"), TrustedProxies: proxies})
	bravo := newLoginFixture(t, Config{Host: host, ShareKey: fairshare.Community("bravo"), TrustedProxies: proxies})
	now := time.Now()
	alpha.srv.now = func() time.Time { return now }
	bravo.srv.now = alpha.srv.now
	guess := func(f *loginFixture, client string) int {
		body := inviteJSON(t, schema.RedeemSetupTokenRequestV1{Token: schema.SetupTokenPrefix + "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"})
		return f.send(t, http.MethodPost, "/v1/setup/redeem", "", body, "127.0.0.1:1000", client).Code
	}
	// 40 guesses, twice the redemptions' burst, from four clients.
	for i := range 40 {
		f := alpha
		if i%2 == 1 {
			f = bravo
		}
		if code := guess(f, fmt.Sprintf("198.51.100.%d", 1+i/10)); code != http.StatusNotFound {
			t.Fatalf("guess %d = %d, want 404", i, code)
		}
	}
	for _, f := range []*loginFixture{alpha, bravo} {
		if code := guess(f, "198.51.100.1"); code != http.StatusTooManyRequests {
			t.Errorf("a client's 11th guess on the host = %d, want 429", code)
		}
	}
	// The operator's own token works at once, from their own address.
	good := inviteJSON(t, schema.RedeemSetupTokenRequestV1{Token: (&operatorFixture{bravo}).hostSetupToken(t, bravo.root.ID)})
	if rec := bravo.send(t, http.MethodPost, "/v1/setup/redeem", "", good, "192.0.2.9:1000"); rec.Code != http.StatusCreated {
		t.Errorf("the operator's own token = %d %s, want 201", rec.Code, rec.Body)
	}
	// The tries stay spent: alpha's 20 are gone from its share of 100.
	left := 0
	for i := range 2 * setupPerServer.burst {
		if setupTake(alpha.srv, addrN(i), now).ok {
			left++
		}
	}
	if left != 80 {
		t.Errorf("%d attempts left to a community after 20 guesses, want 80", left)
	}
}
