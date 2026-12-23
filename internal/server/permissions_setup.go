package server

import (
	"errors"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// handlePutPermissionsSetup serves PUT /v1/permissions/setup (Permissions V2
// B1b, issue #2675, docs/design/permissions-v2/03-design.md §4.1): an
// owner's one-time setup choice, open (the Community member profile) or
// restricted (the Private member profile, which hides the member
// directory); ADR-014 amendment D-B6-2.
// The route is accessOwner and reauthAlways. It refuses, in this order:
//
//  1. a body that is not one well-formed request: 400 invalid_request;
//  2. no caller (authentication off): 401. The choice is an owner's, never
//     the system's;
//  3. a caller who is not a human owner as the guard read it (an operator,
//     a member, an agent; the admin door does not dispatch this route):
//     403 forbidden "owner required", audited;
//  4. a profile cell this server does not enforce yet (enforcedPermissions):
//     409 permissions_conflict;
//  5. whatever the store refuses (store.ChooseSetup), which re-reads the
//     owner mark and the stored choice inside its own IMMEDIATE write
//     transaction: a caller no longer an owner (403 forbidden "owner
//     required"), a choice no longer pending (409 setup_already_chosen),
//     the stale revision (409 permissions_stale).
//
// It does not rely on PUT /v1/permissions's authorization, which admits any
// holder of change_server_settings. A choice that changed cells has the
// post-write effects of PUT /v1/permissions (permissionsWritten).
func (s *Server) handlePutPermissionsSetup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req schema.PermissionsSetupRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the body must be one setup choice: choice (open or restricted) and revision")
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	caller, ok := callerFrom(ctx)
	if !ok {
		writeUnauthenticated(w)
		return
	}
	if caller.Kind != store.PrincipalHuman || !isOwner(caller) {
		s.denyForbidden(w, r, caller, "forbidden", "owner required")
		return
	}
	profile := schema.ProfileCommunity
	if req.Choice == schema.SetupChoiceRestricted {
		profile = schema.ProfilePrivate
	}
	if perm, unenforced, ok := s.unenforcedChange(w, r, schema.PutPermissionsRequestV1{Revision: req.Revision, Profile: profile}); !ok {
		return
	} else if unenforced {
		writeError(w, http.StatusConflict, schema.ErrorCodePermissionsConflict,
			"this server does not enforce "+string(perm)+" yet")
		return
	}

	out, err := s.store.ChooseSetup(ctx, caller.ID, req, s.now())
	switch {
	case err == nil:
	case errors.Is(err, store.ErrSetupOwnerRequired):
		s.denyForbidden(w, r, caller, "forbidden", "owner required")
		return
	case errors.Is(err, store.ErrSetupAlreadyChosen):
		writeError(w, http.StatusConflict, schema.ErrorCodeSetupAlreadyChosen,
			"the setup choice has already been made; change permissions with PUT /v1/permissions")
		return
	default:
		s.writePermissionsRefusal(w, r, caller, err)
		return
	}
	if len(out.Changes) == 0 {
		// The label (and any limit) changed though no cell did: the
		// document is server-wide, as for a cell (design §8.6).
		s.events.notifyPermissionsChangedAll()
	}
	s.answerPermissionsWrite(ctx, w, out.Document, out.Changes)
}
