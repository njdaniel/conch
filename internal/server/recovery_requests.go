package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server/names"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

var (
	recoveryPerAddress = inviteLimit{"recovery_per_address", 10, 10 * time.Minute}
	recoveryPerName    = inviteLimit{"recovery_per_name", 3, time.Hour}
	recoveryPerServer  = inviteLimit{"recovery_per_server", 20, time.Minute}
	// recoveryBurst is a cell host's second limit per address (issue #3420),
	// under the same name: a request spends its community's share of
	// recoveryPerServer whether or not the name exists (giving it back would
	// tell which), so two addresses must not have enough of them to use up
	// what a community may have. recoveryFloor is the least that is while
	// the host is not busy (fairshare.RateOptions.Floor): what three
	// addresses can spend, at once and by the minute, so two leave the
	// community three a minute.
	recoveryBurst = inviteLimit{recoveryPerAddress.name, 3, time.Minute}
	recoveryFloor = 3 * recoveryBurst.burst
)

// The same dummy Argon2id check runs for every admitted submission. The
// minimum response time also covers the extra local writes for eligible names.
// Network delivery happens after the public response.
const recoveryResponseMinimum = 200 * time.Millisecond

type recoveryRequestLimiter struct {
	mu        sync.Mutex
	addresses bucketSet
	names     bucketSet
	server    tokenBucket
	audits    denialCoalescer
	// host, when set, is the host's per-server recovery cap, shared by
	// every cell with a fair share each (design 10-p2-cells.md §10.4.6,
	// issue #3312), and key the share this cell's requests are charged to.
	// server is then unused: the host's total is recoveryPerServer's 20 a
	// minute, whatever the number of cells. The name buckets stay the
	// cell's, so they are keyed (community, name).
	host *fairshare.Rate
	key  fairshare.ShareKey
	// hostAddresses and hostBursts, when set, are the host's buckets per
	// address, in place of addresses: one address has one allowance on the
	// whole host, whatever the number of communities it tries (#3420).
	hostAddresses, hostBursts *addressBuckets
}

// useHost charges l's per-server cap to host's recovery rate under key, and
// its limit per address to the host's buckets (nil in single mode: l keeps
// its own of both).
func (l *recoveryRequestLimiter) useHost(host *HostServices, key fairshare.ShareKey) {
	l.host, l.key = host.recoveryRate(), key
	if b := host.hostBudgetsOf(); b != nil {
		l.hostAddresses, l.hostBursts = &b.recoveryAddrs, &b.recoveryBursts
	}
}

func (l *recoveryRequestLimiter) takeAddress(addr netip.Addr, now time.Time) (bool, time.Duration) {
	if l.hostAddresses != nil {
		return l.takeHostAddress(addr, now)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.addresses.bucket(recoveryPerAddress, limitKey(addr), overflowKey(addr), now).take(recoveryPerAddress, now)
}

// takeHostAddress is takeAddress under a host: one of addr's burst and one of
// its ten, or neither.
func (l *recoveryRequestLimiter) takeHostAddress(addr netip.Addr, now time.Time) (bool, time.Duration) {
	key, overflow := limitKey(addr), overflowKey(addr)
	l.hostBursts.mu.Lock()
	defer l.hostBursts.mu.Unlock()
	burst := l.hostBursts.bucket(recoveryBurst, key, overflow, now)
	if ok, retry := burst.take(recoveryBurst, now); !ok {
		return false, retry
	}
	l.hostAddresses.mu.Lock()
	defer l.hostAddresses.mu.Unlock()
	ok, retry := l.hostAddresses.bucket(recoveryPerAddress, key, overflow, now).take(recoveryPerAddress, now)
	if !ok {
		burst.refund(recoveryBurst, now)
	}
	return ok, retry
}

func (l *recoveryRequestLimiter) takeNameAndServer(name string, now time.Time) (inviteLimit, bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.names.bucket(recoveryPerName, name, inviteOverflowKey, now)
	if ok, retry := b.take(recoveryPerName, now); !ok {
		return recoveryPerName, false, retry
	}
	ok, retry := l.takeServer(now)
	if !ok {
		b.refund(recoveryPerName, now)
	}
	return recoveryPerServer, ok, retry
}

// takeServer spends one of the per-server cap. Under a cell host it is the
// host's rate, under the cell's key: a refusal there, the zero key's
// included, is a refusal (fail closed). The caller holds l.mu.
func (l *recoveryRequestLimiter) takeServer(now time.Time) (bool, time.Duration) {
	if l.host != nil {
		return l.host.Take(l.key, now)
	}
	return l.server.take(recoveryPerServer, now)
}

func (s *Server) handleRequestPasswordRecovery(w http.ResponseWriter, r *http.Request) {
	if !s.passwordRoute(w, r) {
		return
	}
	ctx := r.Context()
	addr := clientAddr(r, s.cfg.TrustedProxies)
	if ok, retry := s.recoveryLimits.takeAddress(addr, s.now()); !ok {
		s.refuseRecoveryRateLimited(w, r, recoveryPerAddress, retry)
		return
	}
	var req schema.RequestPasswordRecoveryV1
	if !decodeInviteBody(w, r, &req) {
		s.auditCodeRefused(r, "recovery_request_refused", "invalid_body")
		return
	}
	if err := req.Validate(); err != nil {
		s.auditCodeRefused(r, "recovery_request_refused", "invalid_name")
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if limit, ok, retry := s.recoveryLimits.takeNameAndServer(names.KeysOf(req.Name).Folded, s.now()); !ok {
		s.refuseRecoveryRateLimited(w, r, limit, retry)
		return
	}
	if _, err := s.passwords.verifyIn(ctx, s.passwords.anonymous, "", "password recovery request"); err != nil {
		s.refuseRecoveryRateLimited(w, r, inviteLimit{name: "recovery_hash_pool"}, hashPoolRetryAfter)
		return
	}
	wait := time.NewTimer(recoveryResponseMinimum)
	defer wait.Stop()
	now := s.now()
	result, err := s.store.RecordRecoveryRequest(ctx, req.Name, addr.String(), now)
	if err != nil {
		// Even a storage failure must answer generically: only the eligible
		// path can fail on the extra writes to the queue and notices.
		slog.ErrorContext(ctx, "recovery requests: record failed", "error", err)
		s.auditCodeRefused(r, "recovery_request_refused", "store_failed")
	} else if result == store.RecoveryRequestIgnored {
		s.auditIgnoredRecoveryRequest(ctx, now)
	}
	select {
	case <-wait.C:
		writeSecretJSON(w, http.StatusAccepted, schema.RequestPasswordRecoveryResponseV1{
			Message: schema.RecoveryRequestAcknowledgment,
		})
	case <-ctx.Done():
	}
	if result == store.RecoveryRequestQueued && s.recoveryNtfy != nil {
		go s.notifyRecoveryRequest(context.WithoutCancel(ctx))
	}
}

func (s *Server) auditIgnoredRecoveryRequest(ctx context.Context, now time.Time) {
	write, count := s.recoveryLimits.audits.admit(0, "ignored", now)
	if !write {
		return
	}
	if _, err := s.store.AppendAuditEventAt(context.WithoutCancel(ctx), inviteAnonymousAuditActor,
		store.AuditRecoveryRequestReceived, "recovery_requests", denialDetail("decision=ignored", count), now); err != nil {
		slog.ErrorContext(ctx, "recovery requests: audit ignored request failed", "error", err)
	}
}

func (s *Server) refuseRecoveryRateLimited(w http.ResponseWriter, r *http.Request, limit inviteLimit, retry time.Duration) {
	s.auditCodeRefused(r, "recovery_request_rate_limited", limit.name)
	writeRateLimited(w, &rateLimitedError{retryAfter: retry})
}

func (s *Server) notifyRecoveryRequest(ctx context.Context) {
	if err := s.recoveryNtfy.RecoveryRequested(ctx); err != nil {
		slog.WarnContext(ctx, "recovery requests: ntfy delivery failed", "error", err)
		s.auditDoor(ctx, "system", "recovery_request_notify_failed", "recovery_requests", err.Error())
		return
	}
	s.auditDoor(ctx, "system", "recovery_request_notify_sent", "recovery_requests", "")
}

func (s *Server) handleGetRecoveryInstructions(w http.ResponseWriter, r *http.Request) {
	instructions, err := s.store.RecoveryInstructions(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "recovery instructions: read failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, schema.RecoveryInstructionsV1{
		Instructions: instructions, OperatorHelp: schema.OperatorRecoveryInstructions,
	})
}

func (s *Server) handlePutRecoveryInstructions(w http.ResponseWriter, r *http.Request) {
	caller, credID, ok := recoveryCaller(w, r)
	if !ok {
		return
	}
	var req schema.PutRecoveryInstructionsRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	err := s.store.PutRecoveryInstructions(r.Context(), auditActor(r.Context()), caller.ID, credID, req, s.now())
	if err != nil {
		s.writeRecoveryRequestError(w, r, caller, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListRecoveryRequests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, credID, ok := recoveryCaller(w, r)
	if !ok {
		return
	}
	var approvalID int64
	if caller.Kind == store.PrincipalAgent {
		d, dispatched := dispatchedHere(r)
		if !dispatched || d.action != schema.AdminActionListRecoveryRequests || d.approvalID <= 0 {
			s.denyForbidden(w, r, caller, "forbidden", "the recovery queue needs operator approval")
			return
		}
		approvalID = d.approvalID
	}
	requests, err := s.store.ListRecoveryRequests(ctx, auditActor(ctx), caller.ID, credID, approvalID, s.now())
	if err != nil {
		s.writeRecoveryRequestError(w, r, caller, err)
		return
	}
	writeSecretJSON(w, http.StatusOK, schema.ListRecoveryRequestsResponseV1{Requests: requests})
}

func (s *Server) handleDismissRecoveryRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, credID, ok := recoveryCaller(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id", "recovery request")
	if !ok {
		return
	}
	if err := s.store.DismissRecoveryRequest(ctx, auditActor(ctx), caller.ID, credID, id, s.now()); err != nil {
		s.writeRecoveryRequestError(w, r, caller, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleIssueRecoveryResetLink(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "recovery request")
	if !ok {
		return
	}
	caller, credID, ok := recoveryCaller(w, r)
	if !ok {
		return
	}
	if caller.Kind == store.PrincipalAgent {
		d, dispatched := dispatchedHere(r)
		if !dispatched || d.action != schema.AdminActionIssueRecoveryResetLink || d.approvalID <= 0 {
			s.denyForbidden(w, r, caller, "forbidden", "a recovery reset link needs an operator")
			return
		}
		if err := s.store.PrepareRecoveryResetHandoff(ctx, auditActor(ctx), caller.ID, credID, d.approvalID, id, s.now()); err != nil {
			s.writeRecoveryRequestError(w, r, caller, err)
			return
		}
		writeSecretJSON(w, http.StatusAccepted, schema.RecoveryResetHandoffV1{RequestID: id, ApprovalID: d.approvalID})
		return
	}
	var approvalID int64
	if query := r.URL.Query(); query.Has("approval_id") {
		var err error
		approvalID, err = strconv.ParseInt(query.Get("approval_id"), 10, 64)
		if err != nil || approvalID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "approval id must be a positive integer")
			return
		}
	}
	if limit, ok, retry := s.inviteLimits.takeCreate(caller.ID, s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, caller.ID, clientAddr(r, s.cfg.TrustedProxies))
		return
	}
	resp, err := s.store.IssueRecoveryResetLink(ctx, auditActor(ctx), caller.ID, credID, id, approvalID, s.now())
	if err != nil {
		s.writeRecoveryRequestError(w, r, caller, err)
		return
	}
	writeSecretJSON(w, http.StatusCreated, resp)
}

func recoveryCaller(w http.ResponseWriter, r *http.Request) (store.Principal, int64, bool) {
	caller, ok := callerFrom(r.Context())
	credID, hasCred := credentialIDFrom(r.Context())
	if !ok || !hasCred {
		writeUnauthenticated(w)
		return store.Principal{}, 0, false
	}
	return caller, credID, true
}

func (s *Server) writeRecoveryRequestError(w http.ResponseWriter, r *http.Request, caller store.Principal, err error) {
	switch {
	case s.refuseLostPermission(w, r, caller, err):
	case errors.Is(err, store.ErrNotFound):
		s.auditDenied(r.Context(), caller, r.Pattern, schema.ErrorCodeRecoveryRequestNotFound)
		writeError(w, http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound, "recovery request not found")
	case errors.Is(err, store.ErrLoginStale):
		writeUnauthenticated(w)
	case errors.Is(err, store.ErrReauthRequired):
		s.auditDenied(r.Context(), caller, r.Pattern, schema.ErrorCodeReauthRequired)
		writeReauthRequired(w)
	default:
		slog.ErrorContext(r.Context(), "recovery requests: operator action failed", "route", r.Pattern, "error", err)
		writeInternalError(w)
	}
}
