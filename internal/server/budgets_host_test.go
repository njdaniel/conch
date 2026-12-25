package server

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
)

// The instance budgets under a cell host (design 10-p2-cells.md §10.6,
// issue #3286): the avatar decoder, the large-MCP places, the gzip workers,
// the server-wide redeem limit and the push wake budget are one host
// budget each, at one Server's figures, divided by community. In single
// mode (Config.Host nil) each Server keeps its own, pinned by
// TestHostServicesNilIsTodaysBudgets, TestHostBudgetsNilInSingleMode and
// each budget's own tests, unedited.

// hostCells builds n Servers over one host, community c0 to c<n-1>.
func hostCells(t *testing.T, n int) (*HostServices, []*Server) {
	t.Helper()
	host := NewHostServices()
	out := make([]*Server, n)
	for i := range out {
		out[i] = newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: host, ShareKey: fairshare.Community(fmt.Sprint("c", i))})
	}
	return host, out
}

func newMCPPrincipals() *mcpLargePrincipals {
	return &mcpLargePrincipals{active: make(map[int64]bool)}
}

// With Config.Host nil no Server draws on a host budget: each takes from
// its own, at today's figures, and the redeem limit is its own bucket.
func TestHostBudgetsNilInSingleMode(t *testing.T) {
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
	checks := []struct {
		name string
		nil  bool
	}{
		{"avatar pool", srv.cfg.Host.avatarPool() == nil},
		{"large-MCP pool", srv.cfg.Host.mcpLargePool() == nil},
		{"redeem rate", srv.cfg.Host.redeemRate() == nil && srv.inviteLimits.host == nil},
		{"push wake rate", srv.cfg.Host.pushWakeRate() == nil},
	}
	for _, c := range checks {
		if !c.nil {
			t.Errorf("%s: a single-mode Server draws on a host budget", c.name)
		}
	}
	// The server-wide redeem limit is today's bucket: 20 at once, then
	// refused with the Retry-After of 20 a minute.
	now := time.Now()
	for i := range defaultRedeemGlobal {
		if _, ok, _ := srv.inviteLimits.takeGlobal(now); !ok {
			t.Fatalf("redemption %d refused under the limit", i)
		}
	}
	limit, ok, retry := srv.inviteLimits.takeGlobal(now)
	if ok || retry != 3*time.Second || limit.name != "redeem_server_wide" || limit.burst != defaultRedeemGlobal {
		t.Errorf("past the limit = (%v, %v, %v), want refused, 3s, redeem_server_wide of 20", limit, ok, retry)
	}
}

// Every Server over a host uses the host's budgets, at one Server's
// figures, so ten cells together hold no more than one Server does.
func TestHostBudgetsShared(t *testing.T) {
	host, cells := hostCells(t, 10)
	b := host.budgets
	for i, s := range cells {
		if s.cfg.Host.avatarPool() != b.avatars || s.cfg.Host.mcpLargePool() != b.mcpLarge ||
			s.inviteLimits.host != b.redeem || s.cfg.Host.pushWakeRate() != b.pushWakes || s.gzWorkers != host.gzWorkers {
			t.Fatalf("cell %d does not use the host's budgets", i)
		}
		if s.inviteLimits.key != s.cfg.ShareKey {
			t.Errorf("cell %d's redemptions are charged to %v, want its own key", i, s.inviteLimits.key)
		}
	}
	figures := []struct {
		name      string
		got, want int
	}{
		{"avatar decoders", b.avatars.Running(), avatarDecodeSlots},
		{"avatar wait (s)", int(b.avatars.MaxWait() / time.Second), int(avatarSlotWait / time.Second)},
		{"large-MCP places", b.mcpLarge.Running(), mcpLargeRequestSlots},
		{"large-MCP queue", b.mcpLarge.Queued(), 0},
		{"gzip workers", cap(host.gzWorkers), defaultGzipWorkers},
		{"redeem per minute", b.redeem.Burst(), defaultRedeemGlobal},
		{"redeem window (s)", int(b.redeem.Window() / time.Second), int(defaultRedeemGlobalWindow / time.Second)},
		{"push wakes per minute", b.pushWakes.Burst(), 600},
	}
	for _, f := range figures {
		if f.got != f.want {
			t.Errorf("%s = %d, want %d", f.name, f.got, f.want)
		}
	}
}

// The host totals: across ten cells at once, at most 1 avatar decode, 2
// large MCP requests and 2 gzip workers, and 20 redemptions.
func TestHostBudgetsHostTotal(t *testing.T) {
	t.Run("avatar decoder", func(t *testing.T) {
		host, cells := hostCells(t, 10)
		hold, ok := cells[0].takeAvatarSlot(context.Background())
		if !ok {
			t.Fatal("the first decode was refused")
		}
		defer hold()
		var wg sync.WaitGroup
		var mu sync.Mutex
		granted := 0
		for _, s := range cells[1:] {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
				if release, ok := s.takeAvatarSlot(ctx); ok {
					mu.Lock()
					granted++
					mu.Unlock()
					release()
				}
			})
		}
		wg.Wait()
		if granted != 0 {
			t.Errorf("%d more decodes ran while one held the host's decoder", granted)
		}
		keys := make([]fairshare.ShareKey, len(cells))
		for i, s := range cells {
			keys[i] = s.cfg.ShareKey
		}
		holding := 0
		for _, u := range host.AvatarUsage(keys...) {
			holding += u.Holding
		}
		if holding != 1 {
			t.Errorf("%d decodes held across the host, want 1", holding)
		}
	})
	t.Run("large-MCP places", func(t *testing.T) {
		_, cells := hostCells(t, 10)
		var releases []func()
		for _, s := range cells {
			for p := int64(1); p <= 3; p++ {
				if release, ok := s.takeMCPLargeSlot(p, newMCPPrincipals()); ok {
					releases = append(releases, release)
				}
			}
		}
		if len(releases) != mcpLargeRequestSlots {
			t.Errorf("%d large MCP requests at once across 10 cells, want %d", len(releases), mcpLargeRequestSlots)
		}
		for _, r := range releases {
			r()
		}
	})
	t.Run("gzip workers", func(t *testing.T) {
		host, cells := hostCells(t, 10)
		taken := 0
		for _, s := range cells {
			select {
			case s.gzWorkers <- struct{}{}:
				taken++
			default:
			}
		}
		if taken != defaultGzipWorkers || len(host.gzWorkers) != defaultGzipWorkers {
			t.Errorf("%d gzip workers taken across 10 cells, want %d", taken, defaultGzipWorkers)
		}
	})
	t.Run("redeem limit", func(t *testing.T) {
		_, cells := hostCells(t, 10)
		now := time.Now()
		granted := 0
		for range 5 {
			for _, s := range cells {
				if _, ok, _ := s.inviteLimits.takeGlobal(now); ok {
					granted++
				}
			}
		}
		if granted != defaultRedeemGlobal {
			t.Errorf("%d redemptions across 10 cells at once, want the host's %d", granted, defaultRedeemGlobal)
		}
	})
}

// A waiting cell gets its fair share while another floods.
func TestHostBudgetsFairShare(t *testing.T) {
	t.Run("avatar decoder: the next turn is the waiting community's", func(t *testing.T) {
		host, cells := hostCells(t, 2)
		alpha, bravo := cells[0], cells[1]
		hold, ok := alpha.takeAvatarSlot(context.Background())
		if !ok {
			t.Fatal("alpha's first decode was refused")
		}
		order := make(chan string, 8)
		var wg sync.WaitGroup
		waitUpload := func(s *Server, name string) {
			wg.Go(func() {
				release, ok := s.takeAvatarSlot(context.Background())
				if !ok {
					order <- name + " refused"
					return
				}
				order <- name
				release()
			})
		}
		for range 3 {
			waitUpload(alpha, "alpha")
		}
		waitFor(t, "alpha's uploads to queue", func() bool { return host.AvatarUsage(alpha.cfg.ShareKey)[0].Waiting == 3 })
		waitUpload(bravo, "bravo")
		waitFor(t, "bravo's upload to queue", func() bool { return host.AvatarUsage(bravo.cfg.ShareKey)[0].Waiting == 1 })
		hold()
		wg.Wait()
		close(order)
		var got []string
		for o := range order {
			got = append(got, o)
		}
		if len(got) != 4 || got[0] != "bravo" {
			t.Errorf("turns after alpha's = %v, want bravo's first, then alpha's three", got)
		}
	})
	t.Run("avatar decoder: a flooder's queue is its share of the host's", func(t *testing.T) {
		host, cells := hostCells(t, 2)
		alpha, bravo := cells[0], cells[1]
		// Bravo decodes once, so it is active (within W).
		release, ok := bravo.takeAvatarSlot(context.Background())
		if !ok {
			t.Fatal("bravo's decode was refused")
		}
		release()
		hold, ok := alpha.takeAvatarSlot(context.Background())
		if !ok {
			t.Fatal("alpha's decode was refused")
		}
		defer hold()
		var wg sync.WaitGroup
		var mu sync.Mutex
		refused := 0
		ctx, cancel := context.WithCancel(context.Background())
		for range 12 {
			wg.Go(func() {
				if release, ok := alpha.takeAvatarSlot(ctx); ok {
					release()
				} else {
					mu.Lock()
					refused++
					mu.Unlock()
				}
			})
		}
		// Alpha's queue bound is ceil(8 / 2) = 4: eight of twelve are
		// refused at once.
		waitFor(t, "alpha's excess to be refused", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return refused == 8
		})
		if w := host.AvatarUsage(alpha.cfg.ShareKey)[0].Waiting; w != 4 {
			t.Errorf("alpha has %d waiting, want its bound of 4", w)
		}
		cancel()
		wg.Wait()
	})
	t.Run("large-MCP places: a flooder holds its share", func(t *testing.T) {
		_, cells := hostCells(t, 2)
		alpha, bravo := cells[0], cells[1]
		ap, bp := newMCPPrincipals(), newMCPPrincipals()
		// Bravo sends one large request, so it is active (within W).
		release, ok := bravo.takeMCPLargeSlot(1, bp)
		if !ok {
			t.Fatal("bravo's large request was refused")
		}
		release()
		var held []func()
		for p := int64(1); p <= 5; p++ {
			if r, ok := alpha.takeMCPLargeSlot(p, ap); ok {
				held = append(held, r)
			}
		}
		if len(held) != 1 {
			t.Errorf("alpha holds %d places while bravo is active, want its share of 1", len(held))
		}
		// The same principal id in bravo is another person: not held.
		r, ok := bravo.takeMCPLargeSlot(1, bp)
		if !ok {
			t.Fatal("bravo's large request was refused during alpha's flood")
		}
		r()
		for _, r := range held {
			r()
		}
	})
	t.Run("large-MCP places: one community alone has today's two", func(t *testing.T) {
		_, cells := hostCells(t, 1)
		ap := newMCPPrincipals()
		r1, ok1 := cells[0].takeMCPLargeSlot(1, ap)
		r2, ok2 := cells[0].takeMCPLargeSlot(2, ap)
		_, ok3 := cells[0].takeMCPLargeSlot(3, ap)
		_, again := cells[0].takeMCPLargeSlot(1, ap)
		if !ok1 || !ok2 || ok3 || again {
			t.Errorf("one community: %v %v %v, principal 1 again %v; want two places, the third refused, one per principal", ok1, ok2, ok3, again)
		}
		if ok1 {
			r1()
		}
		if ok2 {
			r2()
		}
	})
	t.Run("redeem limit: total over active cells, rounded up", func(t *testing.T) {
		_, cells := hostCells(t, 3)
		now := time.Now()
		for _, s := range cells { // all three active
			if _, ok, _ := s.inviteLimits.takeGlobal(now); !ok {
				t.Fatal("a first redemption was refused")
			}
		}
		flood := 1
		for range 30 {
			if _, ok, _ := cells[0].inviteLimits.takeGlobal(now); ok {
				flood++
			}
		}
		if want := 7; flood != want { // ceil(20 / 3)
			t.Errorf("the flooder redeemed %d at once, want its share of %d", flood, want)
		}
		// The others still have theirs.
		for i, s := range cells[1:] {
			if _, ok, _ := s.inviteLimits.takeGlobal(now); !ok {
				t.Errorf("cell %d refused within its share during the flood", i+1)
			}
		}
		// A failed redemption gives its token back to its own share.
		cells[0].inviteLimits.refundGlobal(now)
		if _, ok, _ := cells[0].inviteLimits.takeGlobal(now); !ok {
			t.Error("the flooder could not use its refunded token")
		}
	})
}

// A Server over a host with no share key gets no budget: every one refuses
// (fail closed), never runs unshared.
func TestHostBudgetsZeroKeyRefused(t *testing.T) {
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Host: NewHostServices()})
	if _, ok := srv.takeAvatarSlot(context.Background()); ok {
		t.Error("an avatar decode ran under the zero key")
	}
	if _, ok := srv.takeMCPLargeSlot(1, newMCPPrincipals()); ok {
		t.Error("a large MCP request took a place under the zero key")
	}
	if _, ok, _ := srv.inviteLimits.takeGlobal(time.Now()); ok {
		t.Error("a redemption was counted under the zero key")
	}
}
