package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Preview as member (issue #1515, design docs/design/permission-preview.md
// §3 to §5): an administrator reads, under their own credential, what a named
// member sees. One request header, Conch-Preview-As, on a short allowlist of
// GET routes (route.previewable); guard swaps the caller for the target on
// those routes and the existing handlers answer as the target would.
//
// Nothing here writes anything but one audit row. Nothing runs under preview
// that writes a membership, a credential, a session or a read mark: the
// allowlist is what guarantees it (TestPreviewableRoutesAreReads).

// previewHeader carries the target's principal id, decimal.
const previewHeader = "Conch-Preview-As"

// AuditPreviewViewed is the audit action GET /v1/preview writes: actor the
// administrator, subject principal:<target>, empty detail.
const AuditPreviewViewed = "preview_viewed"

// denyAgentPreview is the audit reason of an agent asking for a preview.
const denyAgentPreview = "agents_no_preview"

// previewContext is who is previewing whom, carried in the request context
// once guard has swapped the caller.
type previewContext struct {
	Actor  store.Principal // the administrator, who authenticated
	Target store.Principal // the member whose view is read
}

type previewKey struct{}

func withPreview(ctx context.Context, pc previewContext) context.Context {
	return context.WithValue(ctx, previewKey{}, pc)
}

// previewFrom returns the preview a request runs under, if any.
func previewFrom(ctx context.Context) (previewContext, bool) {
	pc, ok := ctx.Value(previewKey{}).(previewContext)
	return pc, ok
}

// parsePreviewHeader reads the header's value: a positive decimal. ok is
// false for anything else (empty, signs, spaces, zero). A number too large
// for an id is a valid, unknown id: it is returned as MaxInt64, which
// matches no principal, so it answers the uniform 404.
func parsePreviewHeader(values []string) (id int64, ok bool) {
	if len(values) != 1 || values[0] == "" {
		return 0, false
	}
	v := values[0]
	nonZero := false
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return 0, false
		}
		if v[i] != '0' {
			nonZero = true
		}
	}
	if !nonZero {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return math.MaxInt64, true
	}
	return n, true
}

// previewNeedsAuth wraps a route under --auth off: there is no caller to
// preview from, so the header is refused (design §4.2).
func (s *Server) previewNeedsAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values(previewHeader)) > 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "preview needs authentication")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// previewStep is guard's preview step (design §4.2), run after the caller is
// authenticated and before the class check, whenever the header is present.
// Its order is fixed: route allowlist, caller, target, swap. A request
// without the header passes through untouched.
func (s *Server) previewStep(rt route, next http.Handler) http.Handler {
	// An agent is refused as on every human-only route, and a guest as on
	// every route that is not a guest's; both before the permission test.
	checked := s.refuseAgentCaller(agentRefusal{code: errForbidden.Code, reason: denyAgentPreview, message: "agents cannot preview a member's view"},
		s.membersOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.previewTarget(w, r, next)
		})))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values(previewHeader)
		if len(values) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		caller, ok := callerFrom(r.Context())
		if !ok {
			// Wiring bug: a non-exempt route always has a caller. Deny.
			writeUnauthenticated(w)
			return
		}
		id, valid := parsePreviewHeader(values)
		// 1. The route allowlist, before the target is looked up, so a
		// refused route learns nothing about the target. The audit names the
		// id only when it is one; the raw header is never logged.
		if !rt.previewable {
			as := "preview_as=invalid"
			if valid {
				as = fmt.Sprintf("preview_as=%d", id)
			}
			s.denyForbiddenAudited(w, r, caller.ID, schema.ErrorCodePreviewReadOnly, "this route cannot be read in preview", "", as)
			return
		}
		if !valid {
			writeError(w, http.StatusBadRequest, "invalid_request", "Conch-Preview-As must be a principal id, a positive decimal number")
			return
		}
		checked.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), previewIDKey{}, id)))
	})
}

type previewIDKey struct{}

// previewTarget is the caller and target steps of previewStep, for a human
// that is not a guest.
func (s *Server) previewTarget(w http.ResponseWriter, r *http.Request, next http.Handler) {
	ctx := r.Context()
	caller, _ := callerFrom(ctx)
	id, _ := ctx.Value(previewIDKey{}).(int64)
	target, ok := s.lookAtTarget(w, r, caller, id, fmt.Sprintf("preview_as=%d", id), "preview", previewAIAdminRefusal)
	if !ok {
		return
	}
	if target.ID == caller.ID {
		writeError(w, http.StatusBadRequest, "invalid_request", "cannot preview yourself")
		return
	}

	// 4. The swap. The credential in the context stays the administrator's.
	ctx = withPreview(withCaller(ctx, target), previewContext{Actor: caller, Target: target})
	next.ServeHTTP(w, r.WithContext(ctx))
}

// lookAtTarget is the one rule of who may look at whom (design §4.2 steps 2
// and 3), shared by the preview step and who-can-and-why (issue #3251), for
// a caller that is a human and not a guest: the caller holds manage_members
// and manage_channels, re-read now, and the first one missing in catalog
// order is the one named; an owner target is refused to a caller that is
// not an owner; a target that is unknown, or is neither a member of the
// community nor an enabled agent that is not hidden (IsPreviewTarget), is
// the uniform 404; and an AI administrator is refused to a caller that is
// not an owner (issue #3252), with aiAdminRefusal. as is the audit detail
// of a refusal. It writes the response and returns false when the request
// may not go on.
func (s *Server) lookAtTarget(w http.ResponseWriter, r *http.Request, caller store.Principal, id int64, as, what, aiAdminRefusal string) (store.Principal, bool) {
	ctx := r.Context()
	fail := func(err error, step string) {
		slog.ErrorContext(ctx, what+": "+step+" failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
	}

	// 2. The caller holds both permissions, re-read on every request. The
	// first one missing, in catalog order, is the one named.
	for _, perm := range []schema.Permission{schema.PermManageMembers, schema.PermManageChannels} {
		allowed, err := s.can(ctx, caller, perm)
		if err != nil {
			fail(err, "permission check")
			return store.Principal{}, false
		}
		if allowed {
			continue
		}
		if named := refusedPermission(caller, perm); named != "" {
			s.denyForbiddenAudited(w, r, caller.ID, schema.ErrorCodePermissionDenied,
				fmt.Sprintf("this needs the %s permission, which you do not hold on this server", named), named, as)
			return store.Principal{}, false
		}
		s.denyForbiddenAudited(w, r, caller.ID, "forbidden", "operator role required", "", as)
		return store.Principal{}, false
	}

	// 3. The target. Both reads run whatever the first answer is, so an
	// unknown id and a hidden one cost the same.
	target, err := s.store.PrincipalByID(ctx, id)
	found := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		fail(err, "find target")
		return store.Principal{}, false
	}
	// A member of the community, or an enabled agent that is not hidden
	// (issue #3252).
	member, err := s.store.IsPreviewTarget(ctx, id)
	if err != nil {
		fail(err, "member check")
		return store.Principal{}, false
	}
	// Owner protection comes before the member test, so an owner id gets
	// the honest 403 rather than a 404 that could be probed.
	if found && target.IsOwner() && !caller.IsOwner() {
		s.denyForbiddenAudited(w, r, caller.ID, "forbidden", "only an owner may act on an owner", "", as)
		return store.Principal{}, false
	}
	if !found || !member {
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return store.Principal{}, false
	}
	// An AI administrator is looked at by an owner only (issue #3252).
	refused, err := s.previewAgentOwnerOnly(ctx, caller, target)
	if err != nil {
		fail(err, "AI administrator check")
		return store.Principal{}, false
	}
	if refused {
		s.denyForbiddenAudited(w, r, caller.ID, "forbidden", aiAdminRefusal, "", as)
		return store.Principal{}, false
	}
	return target, true
}

// handlePreview serves GET /v1/preview: the target's standing and effective
// permissions, PreviewResponseV1, and the one audited preview read.
func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pv, ok := previewFrom(ctx)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "preview target required")
		return
	}
	target := pv.Target
	if target.Kind == store.PrincipalAgent {
		s.handlePreviewAgent(w, r, pv)
		return
	}
	perms, revision, err := s.store.EffectivePermissions(ctx, target.ID)
	if err != nil {
		slog.ErrorContext(ctx, "preview: read permissions failed", "principal", pv.Actor.ID, "error", err)
		writeInternalError(w)
		return
	}
	resp := schema.PreviewResponseV1{
		ID:                  target.ID,
		Kind:                schema.PrincipalKind(target.Kind),
		Name:                target.Name,
		Role:                schema.PrincipalRole(target.Role),
		Owner:               target.IsOwner(),
		Permissions:         perms,
		PermissionsRevision: revision,
		MayInvite:           slices.Contains(perms, schema.PermMakeMemberLinks),
		VoiceAllowed:        voiceAllowed(target) && slices.Contains(perms, schema.PermUseVoice),
	}
	if err := resp.Validate(); err != nil {
		slog.ErrorContext(ctx, "preview: invalid answer", "principal", pv.Actor.ID, "error", err)
		writeInternalError(w)
		return
	}
	// Audit first, and fail closed: a preview that cannot be recorded is not
	// given. The actor is the administrator, never the target.
	if _, err := s.store.AppendAuditEvent(ctx, auditActor(ctx), AuditPreviewViewed, fmt.Sprintf("principal:%d", target.ID), ""); err != nil {
		slog.ErrorContext(ctx, "preview: audit failed", "principal", pv.Actor.ID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// principalAttrs are the slog attributes naming who a request is from. Under
// preview that is the administrator, with the target as preview_as, never the
// member being read as (design §12).
func principalAttrs(ctx context.Context, callerID int64) []any {
	if pv, ok := previewFrom(ctx); ok {
		return []any{"principal", pv.Actor.ID, "preview_as", pv.Target.ID}
	}
	return []any{"principal", callerID}
}

// previewRefusedExempt wraps a route that takes no credential (everything
// exempt but /mcp): with the header present it is 403 preview_read_only
// before the handler runs, so a hook token or a sign-in link cannot be used
// under a preview header. There is no caller to name: the audit row's actor
// is inviteAnonymousAuditActor, the subject the route pattern, and the header's
// value is never logged.
func (s *Server) previewRefusedExempt(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values(previewHeader)) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		subject := r.Pattern
		if subject == "" {
			subject = "<unmatched>"
		}
		detail := schema.ErrorCodePreviewReadOnly
		if write, count := s.denials.admit(0, subject+"|"+detail, s.now()); write {
			if _, err := s.store.AppendAuditEvent(context.WithoutCancel(r.Context()), inviteAnonymousAuditActor, "access_denied", subject, denialDetail(detail, count)); err != nil {
				slog.ErrorContext(r.Context(), "preview: audit access_denied failed", "error", err)
			}
		}
		writeJSON(w, http.StatusForbidden, schema.Error{Code: schema.ErrorCodePreviewReadOnly, Message: "this route cannot be read in preview"})
	})
}
