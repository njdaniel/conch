package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Who can, and why (Permissions V2 B7a-2, issue #3251;
// docs/design/permissions-v2/03-design.md §7 items 5 and 8, decisions
// D-B7-1 and D-B7-2). GET /v1/permissions/why?principal=<id>&action=<a>
// [&channel=<id>] answers whether a person or an agent may do one action
// now, and the chain of rules behind it (store.ExplainPermission computes
// both with the functions that decide).
//
// Who may ask about whom is the preview's rule, through the one function
// the preview step uses (lookAtTarget): a human caller that is not a guest,
// holding manage_members and manage_channels, re-read now; only an owner
// asks about an owner; and a target that is unknown, hidden or disabled is
// the uniform 404. Unlike preview, the target may be an agent. Any human
// may ask about themselves, with no permission (§7 item 8): principal
// omitted, or the caller's own id. Agents are refused as callers by the
// route table (agents_no_why), and so is break-glass.
//
// The route is a read: it is not previewable and needs no recent proof. Each
// answer is audited as permissions_explained before it is sent, and one that
// cannot be recorded is not given.

// AuditPermissionsExplained is the row each answer of who-can-and-why
// writes: actor the caller, subject principal:<id> (the principal asked
// about), detail action=<a>, with channel=<id> for a channel act.
const AuditPermissionsExplained = "permissions_explained"

// denyAgentWhy is the access_denied reason of an agent asking who can and
// why.
const denyAgentWhy = "agents_no_why"

// whyAIAdminRefusal refuses a caller who is not an owner asking about an
// AI administrator, as preview refuses previewing one (issue #3252).
const whyAIAdminRefusal = "only an owner may ask why about an AI administrator"

// whyQuery is a parsed who-can-and-why request.
type whyQuery struct {
	principal int64 // 0: the caller
	action    schema.PermissionWhyAction
	channel   int64 // 0: none
}

// parseWhyQuery reads principal, action and channel strictly: each may be
// given once, no other parameter is accepted, action is required and known,
// principal and channel are positive decimals, and channel is given exactly
// for a channel act. A DM or call action is not in the vocabulary, so it is
// refused here like any unknown name. An id too large for an id is a valid,
// unknown one (MaxInt64), as for the preview header. A non-empty message is
// the 400 text.
func parseWhyQuery(r *http.Request) (whyQuery, string) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return whyQuery{}, "query must be valid URL encoding"
	}
	for name := range q {
		switch name {
		case "principal", "action", "channel":
		default:
			return whyQuery{}, "unknown parameter " + strconv.Quote(name) + ": the parameters are principal, action and channel"
		}
	}
	one := func(name string) (string, bool, string) {
		vals, present := q[name]
		if !present {
			return "", false, ""
		}
		if len(vals) != 1 {
			return "", true, name + " must be given once"
		}
		return vals[0], true, ""
	}
	id := func(name string) (int64, string) {
		raw, given, msg := one(name)
		if msg != "" || !given {
			return 0, msg
		}
		if !isDecimal(raw) || strings.Trim(raw, "0") == "" {
			return 0, name + " must be an id, a positive decimal number"
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return math.MaxInt64, ""
		}
		return n, ""
	}
	var out whyQuery
	var msg string
	if out.principal, msg = id("principal"); msg != "" {
		return whyQuery{}, msg
	}
	if out.channel, msg = id("channel"); msg != "" {
		return whyQuery{}, msg
	}
	raw, given, msg := one("action")
	if msg != "" {
		return whyQuery{}, msg
	}
	out.action = schema.PermissionWhyAction(raw)
	if !given || !out.action.Valid() {
		return whyQuery{}, "action must be one of: " + strings.Join(schema.Vocabularies["PermissionWhyAction"], ", ")
	}
	if out.action.ChannelAct() && out.channel == 0 {
		return whyQuery{}, "action " + raw + " needs a channel"
	}
	if !out.action.ChannelAct() && out.channel != 0 {
		return whyQuery{}, "action " + raw + " is a server permission and takes no channel"
	}
	return out, ""
}

// handlePermissionsWhy serves GET /v1/permissions/why.
func (s *Server) handlePermissionsWhy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := callerFrom(ctx)
	if !ok {
		// Authentication off: there is nobody to ask for, or about.
		writeError(w, http.StatusBadRequest, "invalid_request", "who-can-and-why needs authentication")
		return
	}
	if caller.Kind != store.PrincipalHuman {
		// The route table refuses an agent before this (agents_no_why);
		// fail closed if it ever does not.
		writeError(w, http.StatusForbidden, errForbidden.Code, "agents cannot ask who can and why")
		return
	}
	req, msg := parseWhyQuery(r)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_request", msg)
		return
	}
	target := caller
	if req.principal != 0 && req.principal != caller.ID {
		var ok bool
		if target, ok = s.lookAtTarget(w, r, caller, req.principal, fmt.Sprintf("why_about=%d", req.principal), "why", whyAIAdminRefusal); !ok {
			return
		}
	}
	// The channel. A caller holding manage_channels sees every channel, so
	// an unknown one is the channel-not-found 404. Anyone else, who may ask
	// only about themselves, is not told whether a channel they are not in
	// exists: the chain stops at the membership link for both.
	if req.channel != 0 {
		seesAll, ok := s.canOrFail(w, r, caller, schema.PermManageChannels)
		if !ok {
			return
		}
		if seesAll {
			if _, err := s.store.ChannelByID(ctx, req.channel); errors.Is(err, store.ErrNotFound) {
				writeChannelNotFound(w)
				return
			} else if err != nil {
				logStoreErr(ctx, "why: find channel failed", err)
				writeInternalError(w)
				return
			}
		}
	}
	resp, err := s.store.ExplainPermission(ctx, target.ID, req.action, req.channel)
	if err == nil {
		err = resp.Validate()
	}
	if err != nil {
		slog.ErrorContext(ctx, "why: explain failed", "principal", caller.ID, "about", target.ID, "action", req.action, "error", err)
		writeInternalError(w)
		return
	}
	detail := "action=" + string(req.action)
	if req.channel != 0 {
		detail += fmt.Sprintf(" channel=%d", req.channel)
	}
	// Audit first, and fail closed, as preview_viewed: an answer that
	// cannot be recorded is not given. Any member may ask about
	// themselves, so a self-ask is recorded at most once per credential,
	// action and channel in whySelfAuditWindow (a repeat is answered
	// without a row); an ask about someone else is recorded every time.
	audit := true
	var key whyAuditKey
	if target.ID == caller.ID {
		if cred, ok := requestCredentialFrom(ctx); ok {
			key = whyAuditKey{credential: cred.ID, action: req.action, channel: req.channel}
			audit = s.whySelfAudits.reserve(key, s.now())
		}
	}
	if audit {
		if _, err := s.store.AppendAuditEvent(context.WithoutCancel(ctx), auditActor(ctx), AuditPermissionsExplained,
			fmt.Sprintf("principal:%d", target.ID), detail); err != nil {
			if key != (whyAuditKey{}) {
				s.whySelfAudits.forget(key)
			}
			slog.ErrorContext(ctx, "why: audit failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// whySelfAuditWindow is how long a self-ask's permissions_explained row
// stands for repeats of the same question from the same credential.
const whySelfAuditWindow = 10 * time.Minute

// whyAuditSweepAt is the size at which reserve drops expired entries, so
// the map holds about what was asked in the last window.
const whyAuditSweepAt = 1024

// whyAuditKey is one self-asked question: credential, action, channel.
type whyAuditKey struct {
	credential int64
	action     schema.PermissionWhyAction
	channel    int64
}

// whyAuditThrottle remembers when each self-asked question was last
// recorded. Its zero value is ready; it is safe for concurrent use.
type whyAuditThrottle struct {
	mu   sync.Mutex
	seen map[whyAuditKey]time.Time
}

// reserve reports whether key should be recorded at now, and if so marks
// it recorded: a concurrent repeat is then answered without a row.
func (t *whyAuditThrottle) reserve(key whyAuditKey, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if at, ok := t.seen[key]; ok && now.Sub(at) < whySelfAuditWindow && !now.Before(at) {
		return false
	}
	if t.seen == nil {
		t.seen = make(map[whyAuditKey]time.Time)
	}
	if len(t.seen) >= whyAuditSweepAt {
		for k, at := range t.seen {
			if now.Sub(at) >= whySelfAuditWindow || now.Before(at) {
				delete(t.seen, k)
			}
		}
	}
	t.seen[key] = now
	return true
}

// forget undoes a reserve whose row could not be written, so the next ask
// tries again.
func (t *whyAuditThrottle) forget(key whyAuditKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.seen, key)
}
