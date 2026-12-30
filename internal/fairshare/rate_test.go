package fairshare

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// The fair-share rate (design 10-p2-cells.md §10.6, issue #3286). The time
// is an argument, so every test runs on its own fake clock.

var rateEpoch = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// oneBucket is the per-server bucket a Rate replaces (internal/server
// tokenBucket), reduced to one token at a time: the reference a Rate with
// one key must match grant for grant and retry for retry.
type oneBucket struct {
	burst  int
	window time.Duration
	b      rateBucket
}

func (o *oneBucket) take(now time.Time) (bool, time.Duration) {
	spent := o.b.settle(o.burst, o.window, now)
	if w := tokenWait(spent, o.burst, o.window); w != 0 {
		return false, w
	}
	o.b.spent++
	return true, 0
}

// With one key a Rate is one bucket of Burst per Window: the same grants
// and the same Retry-After as the per-server bucket, on any schedule.
func TestRateOneKeyIsOneBucket(t *testing.T) {
	tests := []struct {
		name   string
		burst  int
		window time.Duration
		steps  []time.Duration // the gap before each take
	}{
		{"redeem: a burst of 25 at once", 20, time.Minute, repeatGap(25, 0)},
		{"redeem: one every second", 20, time.Minute, repeatGap(90, time.Second)},
		{"redeem: bursts with pauses", 20, time.Minute, append(repeatGap(22, 0), append([]time.Duration{7 * time.Second}, repeatGap(5, 0)...)...)},
		{"push: 650 at once", 600, time.Minute, repeatGap(650, 0)},
		{"a clock that steps back", 3, time.Minute, []time.Duration{0, 0, 0, -10 * time.Second, 0, 30 * time.Second}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRate("test", RateOptions{Burst: tc.burst, Window: tc.window})
			ref := &oneBucket{burst: tc.burst, window: tc.window}
			key := Community("alpha")
			now := rateEpoch
			for i, gap := range tc.steps {
				now = now.Add(gap)
				gotOK, gotRetry := r.Take(key, now)
				wantOK, wantRetry := ref.take(now)
				if gotOK != wantOK || gotRetry != wantRetry {
					t.Fatalf("take %d: (%v, %v), want (%v, %v) as one bucket", i, gotOK, gotRetry, wantOK, wantRetry)
				}
			}
		})
	}
}

func repeatGap(n int, gap time.Duration) []time.Duration {
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = gap
	}
	return out
}

// Each key's share is the host total over the active keys, rounded up,
// and the host total is never exceeded: shares rounded up sum above it.
func TestRateShare(t *testing.T) {
	tests := []struct {
		active    int
		burst     int
		wantShare int
	}{
		{1, 20, 20},
		{2, 20, 10},
		{3, 20, 7},
		{10, 20, 2},
		{25, 20, 1},
		{10, 600, 60},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("A=%d B=%d", tc.active, tc.burst), func(t *testing.T) {
			r := NewRate("test", RateOptions{Burst: tc.burst, Window: time.Minute})
			keys := make([]ShareKey, tc.active)
			// Every key asks once, so all are active; then each takes
			// what it can, all at one instant.
			total := 0
			for i := range keys {
				keys[i] = Community(fmt.Sprintf("c%d", i))
				if ok, _ := r.Take(keys[i], rateEpoch); ok {
					total++
				}
			}
			if got := r.Share(keys[0], rateEpoch); got != tc.wantShare {
				t.Fatalf("share = %d, want %d", got, tc.wantShare)
			}
			for _, k := range keys {
				for {
					ok, retry := r.Take(k, rateEpoch)
					if !ok {
						if retry < time.Second {
							t.Fatalf("a refusal's retry is %v, want at least 1s", retry)
						}
						break
					}
					total++
				}
			}
			if total > tc.burst {
				t.Errorf("%d taken across the host at once, above the total %d", total, tc.burst)
			}
			for _, k := range keys {
				r.mu.Lock()
				spent := r.keys[k].b.spent
				r.mu.Unlock()
				if int(spent) > tc.wantShare {
					t.Errorf("%v took %v, above its share %d", k, spent, tc.wantShare)
				}
			}
		})
	}
}

// A flooder takes its share and no more while another key is active, and
// the other key still gets its own, minute after minute; the host total
// over any window never passes Burst per Window plus one burst.
func TestRateFloodCannotStarve(t *testing.T) {
	const burst = 20
	r := NewRate("redeem", RateOptions{Burst: burst, Window: time.Minute})
	flooder, quiet := Community("alpha"), Community("bravo")
	now := rateEpoch
	// Bravo redeems once, so it is active when the flood starts.
	if ok, _ := r.Take(quiet, now); !ok {
		t.Fatal("bravo's first redemption was refused")
	}
	var flood, calm int
	const minutes = 10
	for s := 0; s < minutes*60; s++ {
		now = now.Add(time.Second)
		for range 5 { // the flooder tries five times a second
			if ok, _ := r.Take(flooder, now); ok {
				flood++
			}
		}
		if s%6 == 0 { // bravo, ten a minute: within its share
			ok, retry := r.Take(quiet, now)
			if !ok {
				t.Fatalf("second %d: bravo refused (retry %v) during alpha's flood", s, retry)
			}
			calm++
		}
	}
	// Alpha's share is 10 a minute while bravo is active, plus its first
	// burst of 10.
	if max := burst/2*minutes + burst/2; flood > max {
		t.Errorf("alpha took %d in %d minutes, above its share's %d", flood, minutes, max)
	}
	if total := flood + calm + 1; total > burst*minutes+burst {
		t.Errorf("the host gave %d in %d minutes, above %d", total, minutes, burst*minutes+burst)
	}
}

// Keys do not collide: a community's key is its id, so two keys with
// different ids have separate shares however the takes interleave; a
// refund goes back to the key that took.
func TestRateKeysSeparate(t *testing.T) {
	r := NewRate("test", RateOptions{Burst: 4, Window: time.Minute})
	a, b := Community("alpha"), Community("bravo")
	takes := []struct {
		key  ShareKey
		want bool
	}{
		{a, true}, {b, true}, {a, true}, {a, false}, {b, true}, {b, false},
	}
	for i, tc := range takes {
		if ok, _ := r.Take(tc.key, rateEpoch); ok != tc.want {
			t.Fatalf("take %d by %v = %v, want %v", i, tc.key, ok, tc.want)
		}
	}
	r.Refund(a, rateEpoch)
	if ok, _ := r.Take(b, rateEpoch); ok {
		t.Error("bravo took the token alpha was refunded")
	}
	if ok, _ := r.Take(a, rateEpoch); !ok {
		t.Error("alpha could not take back its refunded token")
	}
}

// The zero key is refused, and spends nothing (fail closed).
func TestRateZeroKeyRefused(t *testing.T) {
	r := NewRate("test", RateOptions{Burst: 1, Window: time.Minute})
	if ok, retry := r.Take(ShareKey{}, rateEpoch); ok || retry < time.Second {
		t.Errorf("the zero key = (%v, %v), want refused with a retry", ok, retry)
	}
	if ok, _ := r.Take(Community("alpha"), rateEpoch); !ok {
		t.Error("the zero key's refusal spent the host's token")
	}
}

// Idle keys are forgotten, so a Rate's memory follows its active keys.
func TestRatePrunesIdleKeys(t *testing.T) {
	r := NewRate("test", RateOptions{Burst: 2, Window: time.Minute})
	for i := range 50 {
		r.Take(Community(fmt.Sprintf("c%d", i)), rateEpoch)
	}
	later := rateEpoch.Add(2 * time.Minute)
	r.Take(Community("late"), later)
	r.Take(Community("late"), later)
	r.Take(Community("late"), later) // refused: prunes
	r.mu.Lock()
	n := len(r.keys)
	r.mu.Unlock()
	if n != 1 {
		t.Errorf("%d keys tracked after the others went idle, want 1", n)
	}
}

// Concurrent takes across keys never pass the host total (-race).
func TestRateConcurrentHostTotal(t *testing.T) {
	const burst = 20
	r := NewRate("test", RateOptions{Burst: burst, Window: time.Hour})
	var mu sync.Mutex
	granted := 0
	var wg sync.WaitGroup
	for i := range 10 {
		key := Community(fmt.Sprintf("c%d", i))
		wg.Go(func() {
			for range 10 {
				if ok, _ := r.Take(key, rateEpoch); ok {
					mu.Lock()
					granted++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if granted > burst {
		t.Errorf("%d granted across 10 keys, above the host total %d", granted, burst)
	}
}

// A key past its share may go on up to the floor while the host has half its
// tokens (issue #3420), and has its share and no more once it has not, so a
// flood of many keys still leaves the others theirs.
func TestRateFloor(t *testing.T) {
	key := func(i int) ShareKey { return Community(fmt.Sprint("k", i)) }
	takes := func(r *Rate, k ShareKey, n int, now time.Time) (got int) {
		for range n {
			if ok, _ := r.Take(k, now); ok {
				got++
			}
		}
		return got
	}
	for _, tt := range []struct {
		name string
		// busy keys take one token each first; then one more key takes want.
		floor, busy, want int
	}{
		{"no floor: the share of ten keys", 0, 9, 10},
		{"a floor above the share, on an idle host", 30, 9, 30},
		{"a floor below the share changes nothing", 5, 9, 10},
		{"a floor on a host half spent is the share", 30, 60, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRate("r", RateOptions{Burst: 100, Window: time.Minute, Floor: tt.floor})
			for i := range tt.busy {
				takes(r, key(1+i), 1, rateEpoch)
			}
			if got := takes(r, key(0), 100, rateEpoch); got != tt.want {
				t.Errorf("one more key took %d, want %d", got, tt.want)
			}
		})
	}
	flooded := func(floor int) (got int) {
		r := NewRate("r", RateOptions{Burst: 20, Window: time.Minute, Floor: floor})
		for second := range 180 {
			now := rateEpoch.Add(time.Duration(second) * time.Second)
			for k := range 3 {
				takes(r, key(k), 5, now)
			}
			if second >= 120 {
				got += takes(r, key(3), 1, now)
			}
		}
		return got
	}
	if with, without := flooded(9), flooded(0); with < without || without < 5 {
		t.Errorf("in the third minute of three keys' flood a fourth got %d with the floor and %d without, want its share of 5 in both", with, without)
	}
}
