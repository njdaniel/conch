package server

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server/store"
)

// Rate limits of the invite routes (issue #437, ADR-008 §4).
//
// Preview and redeem are the only routes that anyone may call without a
// credential and that can create something, so they are limited before any
// store work: per client address (clientaddr.go), and redemptions that
// succeed also server-wide, so a leaked open link cannot make accounts in
// bulk. Making invites is limited per principal, operators included.
//
// Each limit is a token bucket: Burst attempts at once, refilled evenly at
// Burst per Window. Failed and successful attempts both spend a token, except
// for the server-wide limit, which counts only redemptions that succeed.
// Password resets share both redemption budgets and refund the server-wide
// token on failure. Like ratelimit.go the buckets are in memory only: a
// restart refills them, so the worst case is one extra burst per restart, a
// deliberate trade for the single-binary deployment.
//
// Past a limit the answer is 429 with Retry-After and rate_limited. Refusals
// are audited as invite_rate_limited, one row per limit and window thinned by
// writeNth, never with the address or a code. Invalid codes on redeem are
// audited as invite_redeem_refused the same way.

// Audit actions written by the invite routes. The store writes the rest
// (store/invites.go).
const (
	auditInviteRateLimited    = "invite_rate_limited"
	auditInviteRedeemRefused  = "invite_redeem_refused"
	inviteAnonymousAuditActor = "anonymous"
)

// inviteLimit is the policy of one token bucket.
type inviteLimit struct {
	// name is what the audit detail calls the limit.
	name   string
	burst  int
	window time.Duration
}

// rate is the refill in tokens per second.
func (l inviteLimit) rate() float64 { return float64(l.burst) / l.window.Seconds() }

// inviteLimits are the four limits. Tests replace them with
// Server.setInviteLimits.
type inviteLimits struct {
	previewPerAddress  inviteLimit
	redeemPerAddress   inviteLimit
	redeemGlobal       inviteLimit
	createPerPrincipal inviteLimit
}

// The recommended defaults of issue #437.
const (
	defaultPreviewPerAddress  = 30
	defaultRedeemPerAddress   = 10
	defaultAddressWindow      = 10 * time.Minute
	defaultRedeemGlobal       = 20
	defaultRedeemGlobalWindow = time.Minute
	defaultCreatePerPrincipal = store.DefaultMemberLinksPerHour // the ceiling of member_links_per_hour (limits.go)
	defaultCreateWindow       = time.Hour

	// maxInviteLimitKeys bounds how many addresses (or principals) one limit
	// keeps a bucket for. Past it, until the next prune drops idle buckets, a
	// new key shares the overflow bucket its caller names: for an address,
	// the one of its wide network (overflowKey). Memory stays bounded however
	// many addresses an attacker has, and one who fills the table from a
	// single network (an IPv6 /48 holds 65,536 /64s) drains only the overflow
	// bucket of that network, not every newcomer's.
	maxInviteLimitKeys = 1 << 16
	// maxInviteOverflowKeys bounds the overflow buckets in turn. Past it,
	// every new key shares the one inviteOverflowKey bucket: reaching it
	// takes addresses in that many distinct wide networks at once.
	maxInviteOverflowKeys = 1 << 12
	// inviteOverflowKey is the overflow bucket, and the prefix of every
	// per-network one. It cannot be an address or a principal id.
	inviteOverflowKey = "overflow"
	// inviteLimitPruneEvery is how often full (idle) buckets are dropped.
	inviteLimitPruneEvery = time.Minute
)

func defaultInviteLimits() inviteLimits {
	return inviteLimits{
		previewPerAddress:  inviteLimit{"preview_per_address", defaultPreviewPerAddress, defaultAddressWindow},
		redeemPerAddress:   inviteLimit{"redeem_per_address", defaultRedeemPerAddress, defaultAddressWindow},
		redeemGlobal:       inviteLimit{"redeem_server_wide", defaultRedeemGlobal, defaultRedeemGlobalWindow},
		createPerPrincipal: inviteLimit{"create_per_principal", defaultCreatePerPrincipal, defaultCreateWindow},
	}
}

// testRelaxedBurst is the burst of each limit a server started with
// Config.TestRelaxInviteLimits raises: more attempts than any suite makes
// within one window, which is all that "relaxed" has to mean.
const testRelaxedBurst = 1_000_000

// testRelaxedInviteLimits are the defaults with the two per-address limits and
// the per-principal create limit raised. The browser suite redeems everything
// from one address, and makes nearly every invite and sign-in link as one
// operator, so either budget would be shared across its specs (issues #609,
// #1161). The server-wide redemption limit stays as it is: the suite does not
// redeem in bulk.
func testRelaxedInviteLimits() inviteLimits {
	l := defaultInviteLimits()
	l.previewPerAddress.burst = testRelaxedBurst
	l.redeemPerAddress.burst = testRelaxedBurst
	l.createPerPrincipal.burst = testRelaxedBurst
	return l
}

// tokenBucket is one bucket. The zero value is full: a key seen for the first
// time has its whole burst.
type tokenBucket struct {
	// spent is how many tokens are missing from a full bucket at time at; a
	// bucket stores what it lacks so that the zero value is full.
	spent float64
	at    time.Time
}

// level is how many tokens are missing at now, after the refill since at. A
// clock that steps back refills nothing.
func (b *tokenBucket) level(l inviteLimit, now time.Time) float64 {
	if b.spent <= 0 {
		return 0
	}
	elapsed := now.Sub(b.at).Seconds()
	if elapsed <= 0 {
		return b.spent
	}
	return math.Max(0, b.spent-elapsed*l.rate())
}

// take spends one token if there is one. When there is not, it reports how
// long until there is, in whole seconds, at least one.
func (b *tokenBucket) take(l inviteLimit, now time.Time) (bool, time.Duration) {
	return b.takeN(l, 1, now)
}

// takeN spends n tokens if there are n, and none of them otherwise: a caller
// that needs several (an agent's post with several attachments, issue #1798)
// never ends up holding some. When there are not n, it reports how long until
// there are, in whole seconds, at least one. More than the burst can never be
// had; that is answered with the whole window.
func (b *tokenBucket) takeN(l inviteLimit, n int, now time.Time) (bool, time.Duration) {
	spent := b.level(l, now)
	if b.at.IsZero() || now.After(b.at) {
		b.at = now
	}
	b.spent = spent
	if spent+float64(n) <= float64(l.burst) {
		b.spent += float64(n)
		return true, 0
	}
	if n > l.burst {
		return false, max(l.window.Truncate(time.Second), time.Second)
	}
	wait := (spent + float64(n) - float64(l.burst)) / l.rate()
	// Less a microsecond, so that float error on a whole number of seconds
	// does not round it up by one.
	return false, max(time.Duration(math.Ceil(wait-1e-6))*time.Second, time.Second)
}

// refund gives back one token taken by take.
func (b *tokenBucket) refund(l inviteLimit, now time.Time) { b.refundN(l, 1, now) }

// refundN gives back n tokens taken by takeN.
func (b *tokenBucket) refundN(l inviteLimit, n int, now time.Time) {
	b.spent = math.Max(0, b.level(l, now)-float64(n))
	if now.After(b.at) {
		b.at = now
	}
}

// bucketSet is the buckets of one limit, by key.
type bucketSet struct {
	buckets map[string]*tokenBucket
	pruned  time.Time
}

// bucket is key's bucket, made if need be. When the set is full, a new key
// gets the bucket of overflow instead.
func (s *bucketSet) bucket(l inviteLimit, key, overflow string, now time.Time) *tokenBucket {
	if s.buckets == nil {
		s.buckets = make(map[string]*tokenBucket)
	}
	if b := s.buckets[key]; b != nil {
		return b
	}
	// By the clock only, so a full table does not make every new key walk it.
	if now.Sub(s.pruned) >= inviteLimitPruneEvery {
		s.pruned = now
		for k, b := range s.buckets {
			if b.level(l, now) == 0 {
				delete(s.buckets, k)
			}
		}
	}
	if len(s.buckets) >= maxInviteLimitKeys {
		key = overflow
		if len(s.buckets) >= maxInviteLimitKeys+maxInviteOverflowKeys {
			key = inviteOverflowKey
		}
		if b := s.buckets[key]; b != nil {
			return b
		}
	}
	b := &tokenBucket{}
	s.buckets[key] = b
	return b
}

// addressBuckets is a bucketSet with a lock of its own, for a limit per
// address that the cells of a host count together (hostBudgets): an address
// has one bucket, not one in each community, and the set one memory bound.
type addressBuckets struct {
	mu sync.Mutex
	bucketSet
}

// inviteLimiter holds every invite limit's buckets and the thinning of their
// audit rows. One lock: every operation is a few arithmetic steps.
type inviteLimiter struct {
	mu                       sync.Mutex
	limits                   inviteLimits
	preview, redeem, creates bucketSet
	// links is member links per hour, by principal, beside the shared
	// creates (takeMemberLink).
	links  bucketSet
	global tokenBucket
	// audits thins invite_rate_limited and invite_redeem_refused rows, by the
	// rule of denialCoalescer. Anonymous refusals are counted under principal
	// 0, which no principal has; the kinds are a fixed handful of strings, so
	// it cannot be grown by varying a request.
	audits denialCoalescer
	// host, when set, is the host's server-wide redeem limit, shared by
	// every cell with a fair share each (design 10-p2-cells.md §10.6, issue
	// #3286), and key the share this cell's redemptions are charged to.
	// global and limits.redeemGlobal's figures are then unused: the host's
	// total is today's 20 a minute, whatever the number of cells.
	host *fairshare.Rate
	key  fairshare.ShareKey
}

func newInviteLimiter(l inviteLimits) *inviteLimiter { return &inviteLimiter{limits: l} }

// newInviteLimiterFor is the limiter of a Server over host (nil in single
// mode: newInviteLimiter's), charging its redemptions to key.
func newInviteLimiterFor(l inviteLimits, host *HostServices, key fairshare.ShareKey) *inviteLimiter {
	lim := newInviteLimiter(l)
	lim.host, lim.key = host.redeemRate(), key
	return lim
}

// takeAddress spends one preview or redeem attempt of addr.
func (l *inviteLimiter) takeAddress(redeem bool, addr netip.Addr, now time.Time) (inviteLimit, bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	limit, set := l.limits.previewPerAddress, &l.preview
	if redeem {
		limit, set = l.limits.redeemPerAddress, &l.redeem
	}
	ok, retry := set.bucket(limit, limitKey(addr), overflowKey(addr), now).take(limit, now)
	return limit, ok, retry
}

// takeGlobal reserves one server-wide redemption. A redemption that then
// fails gives it back with refundGlobal, so only those that succeed count.
//
// Under a cell host it is the host's limit, under the cell's key: a refusal
// there, the zero key's included, is a refusal (fail closed).
func (l *inviteLimiter) takeGlobal(now time.Time) (inviteLimit, bool, time.Duration) {
	if l.host != nil {
		ok, retry := l.host.Take(l.key, now)
		return l.limits.redeemGlobal, ok, retry
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ok, retry := l.global.take(l.limits.redeemGlobal, now)
	return l.limits.redeemGlobal, ok, retry
}

func (l *inviteLimiter) refundGlobal(now time.Time) {
	if l.host != nil {
		l.host.Refund(l.key, now)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.global.refund(l.limits.redeemGlobal, now)
}

// memberLinksLimitName is what the audit detail calls member links per hour
// when it, and not the shared create limit, is the one reached.
const memberLinksLimitName = "member_links_per_hour"

// memberLinkLimit is member links per hour as a bucket policy: perHour, the
// effective value (Server.memberLinksPerHour), which an owner may have
// lowered below the configured create burst, over the create window.
func (l *inviteLimiter) memberLinkLimit(perHour int) inviteLimit {
	return inviteLimit{name: memberLinksLimitName, burst: perHour, window: l.limits.createPerPrincipal.window}
}

// takeCreate spends one creation of principalID under the configured burst:
// sign-in links, recovery and link requests, conversion permits. Member links
// spend from the same bucket too (takeMemberLink), so every creation counts
// toward it.
func (l *inviteLimiter) takeCreate(principalID int64, now time.Time) (inviteLimit, bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	limit := l.limits.createPerPrincipal
	// Principals are made by operators and invites, both limited, so one
	// shared overflow bucket is enough here.
	ok, retry := l.creates.bucket(limit, fmt.Sprint(principalID), inviteOverflowKey, now).take(limit, now)
	return limit, ok, retry
}

// takeMemberLink spends one member link of principalID: one token of the
// shared create bucket (takeCreate's, at the configured burst) and one of the
// principal's member-link bucket, at perHour, the effective member links per
// hour. Both or neither: a refusal by either leaves the other as it was.
//
// The member-link bucket is its own (issue #3156, S1), so an owner's lowered
// limit holds however many sign-in links and other creations refill or spend
// the shared one; and the shared bucket keeps the configured burst, so a
// limit of 0 never touches its overflow bucket, which other principals may
// share. A perHour of 0 refuses every member link without making a bucket.
func (l *inviteLimiter) takeMemberLink(principalID int64, perHour int, now time.Time) (inviteLimit, bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	shared := l.limits.createPerPrincipal
	sharedBucket := l.creates.bucket(shared, fmt.Sprint(principalID), inviteOverflowKey, now)
	if ok, retry := sharedBucket.take(shared, now); !ok {
		return shared, false, retry
	}
	links := l.memberLinkLimit(perHour)
	if perHour <= 0 {
		sharedBucket.refund(shared, now)
		return links, false, max(links.window.Truncate(time.Second), time.Second)
	}
	if ok, retry := l.links.bucket(links, fmt.Sprint(principalID), inviteOverflowKey, now).take(links, now); !ok {
		sharedBucket.refund(shared, now)
		return links, false, retry
	}
	return links, true, 0
}

// refundMemberLink gives back one member link of principalID taken by
// takeMemberLink under perHour, both of its tokens: a request the store
// refused for want of a recent proof (issue #2830), so the retry after
// re-authenticating is the one that counts.
func (l *inviteLimiter) refundMemberLink(principalID int64, perHour int, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	shared := l.limits.createPerPrincipal
	l.creates.bucket(shared, fmt.Sprint(principalID), inviteOverflowKey, now).refund(shared, now)
	if perHour > 0 {
		links := l.memberLinkLimit(perHour)
		l.links.bucket(links, fmt.Sprint(principalID), inviteOverflowKey, now).refund(links, now)
	}
}

// setInviteLimits replaces the limits and forgets every bucket, and hands
// the store the new per-person create burst as the ceiling of links per
// hour (limitCeilings). For tests, before the server serves.
//
// A Server over a host keeps drawing on the host's server-wide redeem limit.
func (s *Server) setInviteLimits(l inviteLimits) {
	s.inviteLimits = newInviteLimiterFor(l, s.cfg.Host, s.cfg.ShareKey)
	s.store.SetLimitCeilings(s.limitCeilings())
}

// refuseInviteRateLimited answers a request refused by limit with 429 and
// Retry-After, and audits it if it is one to write a row for. principalID is
// the caller, or 0 on an anonymous route; addr is the client, logged only in
// its truncated form and never audited.
func (s *Server) refuseInviteRateLimited(w http.ResponseWriter, r *http.Request, limit inviteLimit, retry time.Duration, principalID int64, addr netip.Addr) {
	now := s.now()
	if write, count := s.inviteLimits.audits.admit(principalID, auditInviteRateLimited+"|"+limit.name, now); write {
		actor := inviteAnonymousAuditActor
		if principalID != 0 {
			actor = fmt.Sprintf("principal:%d", principalID)
			slog.WarnContext(r.Context(), "invites: rate limit reached", "limit", limit.name, "principal", principalID)
		} else {
			slog.WarnContext(r.Context(), "invites: rate limit reached", "limit", limit.name, "network", logAddr(addr))
		}
		detail := fmt.Sprintf("limit=%s max=%d window_seconds=%d count=%d", limit.name, limit.burst, int(limit.window/time.Second), count)
		// The caller may already be gone; the refusal must still be recorded.
		actx := context.WithoutCancel(r.Context())
		if _, err := s.store.AppendAuditEvent(actx, actor, auditInviteRateLimited, inviteAuditSubject(r), detail); err != nil {
			slog.ErrorContext(actx, "invites: audit invite_rate_limited failed", "error", err)
		}
	}
	writeRateLimited(w, &rateLimitedError{retryAfter: retry})
}

// auditRedeemRefused records, thinned, that a well-formed code redeemed
// nothing. The detail is the kind of refusal, never the code.
func (s *Server) auditRedeemRefused(r *http.Request, reason string) {
	s.auditCodeRefused(r, auditInviteRedeemRefused, reason)
}

// auditCodeRefused writes action, thinned, for a well-formed code an
// anonymous route refused: an invite's, or a sign-in link's (issue #493).
func (s *Server) auditCodeRefused(r *http.Request, action, reason string) {
	s.auditCodeRefusedDetail(r, &s.inviteLimits.audits, action, "reason="+reason)
}

func (s *Server) auditCodeRefusedDetail(r *http.Request, audits *denialCoalescer, action, detail string) {
	write, count := audits.admit(0, action+"|"+detail, s.now())
	if !write {
		return
	}
	actx := context.WithoutCancel(r.Context())
	if _, err := s.store.AppendAuditEvent(actx, inviteAnonymousAuditActor, action, inviteAuditSubject(r),
		fmt.Sprintf("%s count=%d", detail, count)); err != nil {
		slog.ErrorContext(actx, "invites: audit refused code failed", "action", action, "error", err)
	}
}

// inviteAuditSubject is the route pattern, never the request path.
func inviteAuditSubject(r *http.Request) string {
	if r.Pattern == "" {
		return "<unmatched>"
	}
	return r.Pattern
}
