package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func (s *Server) handleCreatePrincipal(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req schema.CreatePrincipalRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	// principal_created is written with the principal (issue #445).
	principal := store.Principal{}
	created := true
	var err error
	if req.ExternalRef == nil {
		principal, err = s.store.CreatePrincipalAs(ctx, auditActor(ctx), store.PrincipalKind(req.Kind), req.Name)
	} else {
		principal, created, err = s.store.CreatePrincipalWithRefAs(ctx, auditActor(ctx), store.PrincipalKind(req.Kind), req.Name, req.ExternalRef)
	}
	caller, _ := callerFrom(ctx)
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	if errors.Is(err, store.ErrExternalRefConflict) {
		writeError(w, http.StatusConflict, schema.ErrorCodeExternalRefConflict, "external_ref is already assigned to a principal of a different kind")
		return
	}
	if errors.Is(err, store.ErrNameReserved) {
		writeError(w, http.StatusConflict, schema.ErrorCodePrincipalExists, nameReservedMessageFor(err))
		return
	}
	if errors.Is(err, store.ErrDuplicate) {
		writeError(w, http.StatusConflict, schema.ErrorCodePrincipalExists, principalExistsMessage)
		return
	}
	if errors.Is(err, store.ErrNameInvalid) {
		writeError(w, http.StatusBadRequest, "invalid_request", nameInvisibleMessage)
		return
	}
	if errors.Is(err, store.ErrSponsorNotEligible) {
		// An agent is sponsored by whoever creates it, who must be able to
		// sponsor it (issue #3148): another agent never is.
		writeError(w, http.StatusConflict, schema.ErrorCodeSponsorNotEligible, sponsorNotEligibleMessage)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "principals: create failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	status := http.StatusCreated
	if created {
		s.directoryPrincipalChanged(ctx, principal.ID, nil)
	} else {
		status = http.StatusOK
	}
	writeJSON(w, status, schema.CreatePrincipalResponse{Principal: principalFromStore(principal)})
}

// The limits on a person's renames of their own name in a store.RenameWindow
// (issue #441). renamesPerDay is enough to fix a typo or two and too few to
// cycle through other people's names. renameAttemptsPerDay counts refused
// attempts too: a rename refused as taken says the name, or one like it, is
// on the server, and without a bound that would be a free way to ask.
const (
	renamesPerDay        = 5
	renameAttemptsPerDay = 20
)

// handleRenamePrincipal serves PUT /v1/principals/{id}/name (issue #441). A
// person may rename themselves, within the limits above; only their own
// renames and attempts count toward them. An operator may rename anyone with
// no limit, and an operator's rename of someone else counts toward nothing:
// an operator may already create a principal with any name, and an
// operator's cleanup must not fail on a limit. (Hiding an account renames it
// with the same store write, but through POST /v1/principals/{id}/hide, not
// this route.) An agent may not rename itself: its name is set with its
// manifest by an operator. Refusals of who may rename are audited as
// access_denied, and are decided before the body is read or the principal
// looked up, so a caller cannot probe which principals exist. The new name
// meets the create rule, must have something a reader can see (400), must not
// be reserved for hidden principals (409 principal_exists, saying so), and
// must not clash with anyone else's (409 principal_exists; for a person
// renaming themselves the refusal is also audited, without the name, as
// principal_rename_refused).
func (s *Server) handleRenamePrincipal(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	var lim store.RenameLimits // the self limits, set below for any caller
	self := false
	caller, authed := callerFrom(ctx)
	// No caller is AuthOff, where the route is open like every other. A
	// caller without manage_members renames only itself, within the limits
	// (ADR-014 design §7.2).
	administers := !authed
	if authed {
		if administers, ok = s.canOrFail(w, r, caller, schema.PermManageMembers); !ok {
			return
		}
	}
	if !administers {
		if caller.ID != id {
			s.denyForbiddenFor(w, r, caller, "forbidden", "operator role or the principal itself required",
				refusedPermission(caller, schema.PermManageMembers))
			return
		}
		if caller.Kind != store.PrincipalHuman {
			s.denyForbidden(w, r, caller, schema.ErrorCodeHumanRequired, "an agent's name is set by an operator")
			return
		}
		self = true
	}

	if !self && s.ownerProtected(w, r, id) {
		return
	}
	var req schema.RenamePrincipalRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	// The store decides the standing again under its write lock: a caller
	// that lost manage_members since the check above renames only itself,
	// within the self limits (ADR-014 design §7.2, ADR-010 D7).
	var actorID int64
	if authed {
		actorID = caller.ID
		lim = store.RenameLimits{Renames: renamesPerDay, Attempts: renameAttemptsPerDay}
	}
	res, err := s.store.RenamePrincipalAs(ctx, auditActor(ctx), actorID, id, req.Name, lim, s.now())
	var limited *store.RenameLimitedError
	switch {
	case errors.Is(err, store.ErrManageMembersRequired):
		s.denyForbiddenFor(w, r, caller, "forbidden", "operator role or the principal itself required",
			refusedPermission(caller, schema.PermManageMembers))
		return
	case errors.Is(err, store.ErrOwnerProtected):
		s.denyForbidden(w, r, caller, "forbidden", "only an owner may act on an owner")
		return
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	case errors.Is(err, store.ErrGuestNotHideable):
		// Issue #705, review F10: a guest's name is its handle, whoever asks.
		writeGuestNotHideable(w)
		return
	case errors.Is(err, store.ErrNameInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", nameInvisibleMessage)
		return
	case errors.Is(err, store.ErrNameReserved):
		// Not counted as a refused attempt: it says nothing of who is on the
		// server, which is what the attempt limit guards.
		writeError(w, http.StatusConflict, schema.ErrorCodePrincipalExists, nameReservedMessageFor(err))
		return
	case errors.Is(err, store.ErrDuplicate):
		if self {
			// The rename rolled back; the attempt is recorded on its own,
			// and still counts if the client has gone.
			if err := s.store.RecordRenameRefused(context.WithoutCancel(ctx), id, s.now()); err != nil {
				slog.ErrorContext(ctx, "principals: audit refused rename failed", "principal", id, "error", err)
			}
		}
		writeError(w, http.StatusConflict, schema.ErrorCodePrincipalExists, principalExistsMessage)
		return
	case errors.As(err, &limited):
		seconds := max(1, int(math.Ceil(limited.Until.Sub(s.now()).Seconds())))
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeJSON(w, http.StatusTooManyRequests, schema.Error{
			Code: schema.ErrorCodeRateLimited,
			Message: fmt.Sprintf("you may change your name at most %d times, and try at most %d times, a day",
				renamesPerDay, renameAttemptsPerDay),
			RetryAfterSeconds: seconds,
		})
		return
	case err != nil:
		slog.ErrorContext(ctx, "principals: rename failed", "principal", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if res.Changed {
		// Rosters carry names: every events socket rebuilds its roster and
		// sends it if it changed. Messages carry author ids, so clients show
		// the new name on old messages once they reread the member list.
		s.events.notifyRosters()
		// And the member directory carries names (design §13.6).
		s.directoryPrincipalChanged(ctx, id, nil)
	}
	writeJSON(w, http.StatusOK, schema.RenamePrincipalResponseV1{Principal: principalFromStore(res.Principal)})
	if res.Changed {
		// A direct message shows it to people outside both. Who they are is
		// looked up in the background: the time of this answer must not say
		// whether one of them is connected.
		s.dmRenames.add(id)
	}
}

// The refusals every name write shares (issue #441).
const (
	principalExistsMessage = "a principal with this name, or one that looks the same, already exists"
	// nameReservedMessage answers a name only a hide gives (issue #445),
	// with the 409 a taken name gets: clients already ask for another.
	nameReservedMessage  = "names beginning with " + schema.HiddenPrincipalNamePrefix + " are reserved; choose another"
	nameInvisibleMessage = "schema: principal name must have a character a reader can see"
	// guestNameReservedMessage answers a permanent name in the guest
	// namespace (issue #705), which only the server gives, to guests.
	guestNameReservedMessage = "names beginning with " + schema.ReservedGuestNameKeyPrefix + ", or with a look-alike of it, are reserved for guests; choose another"
	// serverNameReservedMessage answers the server's own name (issue #760).
	// It states the rule and does not repeat the name: the caller knows
	// what it asked for.
	serverNameReservedMessage = "the server's name, and any name that looks the same, is reserved; choose another"
)

// nameReservedMessageFor is the message of a 409 for a reserved name: the
// guest namespace's, the server name's or the hidden prefix's.
func nameReservedMessageFor(err error) string {
	switch {
	case errors.Is(err, store.ErrGuestNameReserved):
		return guestNameReservedMessage
	case errors.Is(err, store.ErrServerNameReserved):
		return serverNameReservedMessage
	}
	return nameReservedMessage
}

// writeGuestNotHideable is the 409 for a rename or hide of a guest.
func writeGuestNotHideable(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, schema.ErrorCodeGuestNotHideable,
		"a guest keeps its handle: it is not renamed or hidden; end the visit instead")
}

func principalFromStore(principal store.Principal) schema.PrincipalV0 {
	return schema.PrincipalV0{
		ID:   principal.ID,
		Kind: schema.PrincipalKind(principal.Kind),
		Name: principal.Name,
		// The wire timestamp is always UTC; store values carry the server's
		// local zone.
		CreatedAt: principal.CreatedAt.UTC(),
	}
}
