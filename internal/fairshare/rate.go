package fairshare

import (
	"math"
	"sync"
	"time"
)

// Rate is the fair-share rule of §10.4 on a host token bucket, for the
// budgets that count events in a window rather than slots held: the
// server-wide redeem limit and the push wake budget (design 10-p2-cells.md
// §10.6, issue #3286).
//
// The host bucket holds Burst tokens, refilled evenly at Burst per Window,
// and every take spends one of them: the host total never exceeds Burst in
// a burst nor Burst per Window over time, whatever the number of keys (the
// aggregate-limit rule: adding a community never adds quota). Each key also
// has a bucket of its share, s = ceil(Burst / A) tokens refilled at s per
// Window, where A is the number of active keys; a take needs a token in
// both. A key is active while it asks, or asked within the activity window.
//
// With one key the key's bucket and the host's are the same size and are
// spent and refilled together, so the pair answers exactly as one bucket of
// Burst per Window: the same grants and the same retry.
//
// Nothing of it is package-level, so every Rate is its own. The caller
// passes the time, so a Rate serves callers with their own clocks; a time
// earlier than the last one seen refills nothing.
type Rate struct {
	name   string
	burst  int
	window time.Duration
	active time.Duration
	floor  int

	mu   sync.Mutex
	host rateBucket
	keys map[ShareKey]*rateKey
}

// RateOptions configure a Rate.
type RateOptions struct {
	// Burst is the host total: tokens at once, and per Window. At least 1.
	Burst int
	// Window is the refill period of Burst. At least one second.
	Window time.Duration
	// ActiveWindow is how long after its last take a key counts toward A.
	// Zero means Window.
	ActiveWindow time.Duration
	// Floor, when more than a key's share, is what the key may have instead
	// while at least half of the host's tokens are left (issue #3420): with
	// many keys active a share is so small that a few callers use it up,
	// though the host is idle. Once the host is busier than that, a key has
	// its share and no more, so the rest is there for the others' shares.
	// Zero is no floor.
	Floor int
}

// rateKey is one key's part of a Rate. Guarded by Rate.mu.
type rateKey struct {
	b    rateBucket
	last time.Time // the last take asked for, granted or not
}

// rateBucket stores what it lacks of a full bucket, so the zero value is
// full.
type rateBucket struct {
	spent float64
	at    time.Time
}

// NewRate builds a Rate. name is for the caller's messages; the Rate logs
// nothing.
func NewRate(name string, opts RateOptions) *Rate {
	r := &Rate{
		name:   name,
		burst:  max(1, opts.Burst),
		window: max(time.Second, opts.Window),
		active: opts.ActiveWindow,
		floor:  min(opts.Floor, max(1, opts.Burst)),
		keys:   make(map[ShareKey]*rateKey),
	}
	if r.active <= 0 {
		r.active = r.window
	}
	return r
}

// Name is the name the Rate was built with.
func (r *Rate) Name() string { return r.name }

// Burst is the host total.
func (r *Rate) Burst() int { return r.burst }

// Window is the refill period of the host total.
func (r *Rate) Window() time.Duration { return r.window }

// Take spends one token of key's share and one of the host total at now,
// or neither. When it cannot, retry is how long until it could at the
// current share, in whole seconds and at least one. The zero key is always
// refused: a caller that forgot its key must not share one with every other
// such caller.
func (r *Rate) Take(key ShareKey, now time.Time) (ok bool, retry time.Duration) {
	if key.IsZero() {
		return false, r.window.Truncate(time.Second)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := r.keys[key]
	if k == nil {
		k = &rateKey{}
		r.keys[key] = k
	}
	if now.After(k.last) {
		k.last = now
	}
	hostSpent := r.host.settle(r.burst, r.window, now)
	share := r.allowanceLocked(now)
	keySpent := k.b.settle(share, r.window, now)
	hostWait := tokenWait(hostSpent, r.burst, r.window)
	keyWait := tokenWait(keySpent, share, r.window)
	if hostWait == 0 && keyWait == 0 {
		r.host.spent++
		k.b.spent++
		return true, 0
	}
	r.pruneLocked(now)
	return false, max(hostWait, keyWait)
}

// Refund gives back one token taken by Take under key: to the host total,
// and to key's share if it is still tracked.
func (r *Rate) Refund(key ShareKey, now time.Time) {
	if key.IsZero() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.host.spent = math.Max(0, r.host.settle(r.burst, r.window, now)-1)
	if k := r.keys[key]; k != nil {
		share := r.allowanceLocked(now)
		k.b.spent = math.Max(0, k.b.settle(share, r.window, now)-1)
	}
}

// Share is key's share at now, s = ceil(Burst / A), with key counted as
// active: for tests and metrics.
func (r *Rate) Share(key ShareKey, now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.activeLocked(now)
	if k := r.keys[key]; k == nil || !r.isActive(k, now) {
		a++
	}
	return ceilDiv(r.burst, max(1, a))
}

// allowanceLocked is what a key may have now: its share, or the floor while
// the host has at least half its tokens. The caller holds r.mu.
func (r *Rate) allowanceLocked(now time.Time) int {
	share := r.shareLocked(now)
	if share < r.floor && 2*r.host.level(r.burst, r.window, now) <= float64(r.burst) {
		return r.floor
	}
	return share
}

// shareLocked is the share at now, every active key counted (the asking
// key has just been marked active).
func (r *Rate) shareLocked(now time.Time) int {
	return ceilDiv(r.burst, max(1, r.activeLocked(now)))
}

func (r *Rate) activeLocked(now time.Time) int {
	n := 0
	for _, k := range r.keys {
		if r.isActive(k, now) {
			n++
		}
	}
	return n
}

func (r *Rate) isActive(k *rateKey, now time.Time) bool {
	return !k.last.IsZero() && now.Sub(k.last) < r.active
}

// pruneLocked forgets keys that are neither active nor owed a refill, so a
// Rate's memory follows its active keys. A forgotten key's bucket was full,
// which is what a new one is.
func (r *Rate) pruneLocked(now time.Time) {
	share := r.shareLocked(now)
	for key, k := range r.keys {
		if !r.isActive(k, now) && k.b.level(share, r.window, now) == 0 {
			delete(r.keys, key)
		}
	}
}

// level is how many tokens b lacks at now, after the refill since b.at at
// burst per window. A time before b.at refills nothing.
func (b *rateBucket) level(burst int, window time.Duration, now time.Time) float64 {
	if b.spent <= 0 {
		return 0
	}
	elapsed := now.Sub(b.at).Seconds()
	if elapsed <= 0 {
		return b.spent
	}
	return math.Max(0, b.spent-elapsed*float64(burst)/window.Seconds())
}

// settle applies the refill up to now and returns what b then lacks.
func (b *rateBucket) settle(burst int, window time.Duration, now time.Time) float64 {
	b.spent = b.level(burst, window, now)
	if b.at.IsZero() || now.After(b.at) {
		b.at = now
	}
	return b.spent
}

// tokenWait is zero when a bucket lacking spent of burst has a token, and
// otherwise how long until it has, in whole seconds and at least one: the
// arithmetic of the per-server buckets it replaces (internal/server
// tokenBucket.takeN), so one key answers as they did.
func tokenWait(spent float64, burst int, window time.Duration) time.Duration {
	if spent+1 <= float64(burst) {
		return 0
	}
	wait := (spent + 1 - float64(burst)) / (float64(burst) / window.Seconds())
	// Less a microsecond, so that float error on a whole number of seconds
	// does not round it up by one.
	return max(time.Duration(math.Ceil(wait-1e-6))*time.Second, time.Second)
}
