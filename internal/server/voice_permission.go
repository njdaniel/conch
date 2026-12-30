package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// handleVoicePermission serves PUT /v1/principals/{id}/voice-permission
// (ADR-013 decision 4, issue #984): a holder of manage_members switches a
// person's voice off or on at any time, with immediate effect on live media.
// An agent has the same switch (ADR-014 A4, issue #3241): it is stored and
// audited alike. No agent is in a voice room until the voice routes take
// agents (#3242), and what the switch does to its live media is #3243's.
// The route table gives the access class (manage_members) and the
// recent-authentication rule; owner protection (ADR-010) comes before any
// lookup, and the store re-checks it in the write's transaction.
//
// Off is the brake under the role's use_voice (ADR-014 design §5). After the
// commit, when the person no longer holds use_voice, the poller's immediate
// hook removes them from every room by name with their companion and viewer,
// and a share they hold goes with them. It runs before the answer and never
// fails the request; a refusal from LiveKit is left to the next pass. No room
// is rotated. It also runs on a repeat of "off" that changed nothing, so a
// removal a crash cut short is finished. Turning voice on changes nothing
// live: the person joins again.
//
// With ?dry_run=1 (Permissions V2 B7a, permissions_dry_run.go) the same
// checks run, the store's write runs in its transaction and is rolled back,
// and neither the notice nor the media hook runs: the answer is
// PrincipalBrakeDryRunResponseV1. A malformed query is 400 invalid_request
// before anything else.
func (s *Server) handleVoicePermission(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dry, ok := dryRunQuery(w, r)
	if !ok {
		return
	}
	// With authentication off there is no caller and the server is open to
	// everyone, as for every administration route; the route table has
	// already refused an unauthenticated request when it is required.
	caller, authed := callerFrom(ctx)
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	if s.ownerProtected(w, r, id) {
		return
	}
	var req voicePermissionBody
	if !decodeInviteBody(w, r, &req) {
		return
	}
	allowed := req.VoiceAllowed
	callerID := int64(0) // authentication off: no caller to recheck
	if authed {
		callerID = caller.ID
	}
	var (
		changed bool
		cons    store.DryRunConsequences
		err     error
	)
	if dry {
		changed, cons, err = s.store.SetVoiceAllowedDry(ctx, auditActor(ctx), callerID, id, allowed)
	} else {
		changed, err = s.store.SetVoiceAllowed(ctx, auditActor(ctx), callerID, id, allowed)
	}
	switch {
	case errors.Is(err, store.ErrOwnerProtected):
		s.denyForbidden(w, r, caller, "forbidden", "only an owner may act on an owner")
		return
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	case errors.Is(err, store.ErrPermissionDenied):
		// The caller lost manage_members between the route guard and the
		// write (design §7.1): the guard's own answer.
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, "this needs the manage_members permission",
			refusedPermission(caller, schema.PermManageMembers))
		return
	case err != nil:
		slog.ErrorContext(ctx, "voice: set voice permission failed", "principal", id, "error", err)
		writeInternalError(w)
		return
	}
	if dry {
		writeJSON(w, http.StatusOK, schema.PrincipalBrakeDryRunResponseV1{
			DryRun: true, PrincipalID: id, VoiceAllowed: &allowed, Changed: changed,
			Consequences: s.dryRunConsequences(cons),
		})
		return
	}
	if changed {
		// A brake changes one person's permissions: they alone are told
		// (ADR-014 design §8.6).
		s.events.notifyPermissionsChanged(id)
	}
	if !allowed {
		s.voiceAfterVoiceOff(ctx, id)
	}
	writeJSON(w, http.StatusOK, schema.VoicePermissionResponseV1{PrincipalID: id, VoiceAllowed: allowed, Changed: changed})
}

// voiceAfterVoiceOff runs the poller's immediate hook for a person whose
// voice was switched off, when they no longer hold use_voice. An owner is not
// bound by the brake (design §5) and stays; a failed read of the right fails
// closed and removes them, and the next pass judges again.
func (s *Server) voiceAfterVoiceOff(ctx context.Context, id int64) {
	holds, err := s.store.Permitted(context.WithoutCancel(ctx), id, schema.PermUseVoice)
	if err != nil {
		slog.ErrorContext(ctx, "voice: read use_voice after switch-off failed; removing from voice", "principal", id, "error", err)
	} else if holds {
		return
	}
	s.voicePrincipalLostAccess(ctx, id, voiceReasonVoiceOff)
}

// voicePermissionBody is schema.VoicePermissionRequestV1 as the route reads
// it: the field must be present and not null, because a plain bool would read
// an empty object as "off". Unknown fields are refused, as for every body;
// trailing data is refused by the caller's decoder (decodeInviteBody).
type voicePermissionBody struct {
	schema.VoicePermissionRequestV1
}

func (b *voicePermissionBody) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if v, ok := raw["voice_allowed"]; !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return errors.New("voice_allowed is required")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(&b.VoicePermissionRequestV1)
}
