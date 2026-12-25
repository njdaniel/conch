package push

import (
	"fmt"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
)

// The wake limiter under a cell host (design 10-p2-cells.md §10.6, issue
// #3286; S-F5): each cell's sender keeps its own limiter, so a
// registration's state is keyed by (community, registration), and every
// wake also needs a token of the host's budget under the cell's key. The
// single-mode limiter (host nil) is pinned unchanged by TestLimiter.

// cellLimiters builds one limiter per community over one host budget, each
// on the same clock.
func cellLimiters(c *clock, host *fairshare.Rate, perCell int, ids ...string) []*limiter {
	out := make([]*limiter, len(ids))
	for i, id := range ids {
		out[i] = newLimiter(perCell, c.Now).sharing(host, fairshare.Community(id))
	}
	return out
}

func TestLimiterUnderHost(t *testing.T) {
	t.Run("single mode: no host budget", func(t *testing.T) {
		c := newClock()
		l := newLimiter(600, c.Now)
		if l.host != nil || !l.key.IsZero() {
			t.Fatal("a limiter built without a host draws on one")
		}
	})
	t.Run("the same registration id in two cells is two registrations", func(t *testing.T) {
		c := newClock()
		host := fairshare.NewRate("push_wakes", fairshare.RateOptions{Burst: DefaultMaxPerMinute, Window: time.Minute})
		cells := cellLimiters(c, host, 600, "alpha", "bravo")
		// The spike's forced-equal id (report §4): both cells hold
		// registration "r" of principal 1.
		r := Target{RegistrationID: "r", PrincipalID: 1}
		if got := cells[0].admit(r); got != "" {
			t.Fatalf("alpha's first wake of r = %q", got)
		}
		if got := cells[0].admit(r); got != OutcomeCoalesced {
			t.Fatalf("alpha's second wake of r = %q, want coalesced", got)
		}
		if got := cells[1].admit(r); got != "" {
			t.Errorf("bravo's first wake of its own r = %q: alpha's coalescing reached it", got)
		}
		// A backoff in alpha leaves bravo's r alone.
		cells[0].networkFailed("r", c.Now())
		c.Advance(CoalesceWindow)
		if got := cells[0].admit(r); got != OutcomeBackoff {
			t.Errorf("alpha's r after a failure = %q, want backoff", got)
		}
		if got := cells[1].admit(r); got != "" {
			t.Errorf("bravo's r after alpha's failure = %q, want a wake", got)
		}
	})
	t.Run("the host total bounds every cell together", func(t *testing.T) {
		c := newClock()
		const total = 40
		host := fairshare.NewRate("push_wakes", fairshare.RateOptions{Burst: total, Window: time.Minute})
		ids := make([]string, 10)
		for i := range ids {
			ids[i] = fmt.Sprint("c", i)
		}
		// Each cell's own budget is today's per-server figure, far above
		// the host's: only the host can bound them.
		cells := cellLimiters(c, host, 600, ids...)
		sent := 0
		for i := range 100 {
			for j, l := range cells {
				if l.admit(Target{RegistrationID: fmt.Sprint("r", i), PrincipalID: int64(1000*j + i)}) == "" {
					sent++
				}
			}
		}
		if sent > total {
			t.Errorf("%d wakes across 10 cells at once, above the host's %d", sent, total)
		}
		if sent < total-len(cells) {
			t.Errorf("%d wakes across 10 cells at once, well below the host's %d", sent, total)
		}
	})
	t.Run("a flooding cell gets its share, the other its own", func(t *testing.T) {
		c := newClock()
		const total = 40
		host := fairshare.NewRate("push_wakes", fairshare.RateOptions{Burst: total, Window: time.Minute})
		cells := cellLimiters(c, host, 600, "alpha", "bravo")
		flood, quiet := cells[0], cells[1]
		// Bravo wakes once, so it is active when the flood starts.
		if got := quiet.admit(Target{RegistrationID: "q0", PrincipalID: 1}); got != "" {
			t.Fatalf("bravo's first wake = %q", got)
		}
		n := 0
		for s := range 300 {
			c.Advance(time.Second)
			for i := range 10 {
				if flood.admit(Target{RegistrationID: fmt.Sprint("f", s, "-", i), PrincipalID: int64(s*10 + i)}) == "" {
					n++
				}
			}
			if s%5 == 0 { // bravo, 12 a minute: within its share of 20
				if got := quiet.admit(Target{RegistrationID: fmt.Sprint("q", s+1), PrincipalID: int64(s + 1)}); got != "" {
					t.Fatalf("second %d: bravo's wake = %q during alpha's flood", s, got)
				}
			}
		}
		// Alpha's share is 20 a minute, plus its first burst of 20.
		if max := total/2*5 + total/2; n > max {
			t.Errorf("alpha sent %d wakes in 5 minutes, above its share's %d", n, max)
		}
	})
	t.Run("a refused host token spends nothing of the cell's own", func(t *testing.T) {
		c := newClock()
		host := fairshare.NewRate("push_wakes", fairshare.RateOptions{Burst: 1, Window: time.Minute})
		l := cellLimiters(c, host, 80, "alpha")[0] // a person's share of 10
		if got := l.admit(Target{RegistrationID: "a", PrincipalID: 7}); got != "" {
			t.Fatalf("first wake = %q", got)
		}
		if got := l.admit(Target{RegistrationID: "b", PrincipalID: 7}); got != OutcomeOverBudget {
			t.Fatalf("past the host = %q, want over_budget", got)
		}
		l.mu.Lock()
		pb, global := l.principals[7].tokens, l.global.tokens
		l.mu.Unlock()
		if pb != 9 || global != 79 {
			t.Errorf("after one wake and one host refusal: person %v, cell %v; want 9 and 79", pb, global)
		}
	})
	t.Run("an undone wake gives the host token back", func(t *testing.T) {
		c := newClock()
		host := fairshare.NewRate("push_wakes", fairshare.RateOptions{Burst: 1, Window: time.Minute})
		cells := cellLimiters(c, host, 600, "alpha")
		out, undo := cells[0].admitUndo(Target{RegistrationID: "a", PrincipalID: 1})
		if out != "" || undo == nil {
			t.Fatalf("first wake = %q", out)
		}
		undo()
		if got := cells[0].admit(Target{RegistrationID: "b", PrincipalID: 2}); got != "" {
			t.Errorf("after the undo = %q, want the host token back", got)
		}
	})
	t.Run("the zero key is over budget (fail closed)", func(t *testing.T) {
		c := newClock()
		host := fairshare.NewRate("push_wakes", fairshare.RateOptions{Burst: DefaultMaxPerMinute, Window: time.Minute})
		l := newLimiter(600, c.Now).sharing(host, fairshare.ShareKey{})
		if got := l.admit(Target{RegistrationID: "a", PrincipalID: 1}); got != OutcomeOverBudget {
			t.Errorf("a wake under the zero key = %q, want over_budget", got)
		}
	})
}
