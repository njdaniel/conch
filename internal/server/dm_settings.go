package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func (s *Server) handleGetDMPreferences(w http.ResponseWriter, r *http.Request) {
	caller, ok := dmCaller(w, r)
	if !ok {
		return
	}
	prefs, err := s.store.DMPreferences(r.Context(), caller.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "dms: read contact preference failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

func (s *Server) handlePutDMPreferences(w http.ResponseWriter, r *http.Request) {
	caller, ok := dmCaller(w, r)
	if !ok {
		return
	}
	var req schema.DMPreferencesV1
	if err := decodeJSONBody(w, r, &req); err != nil || req.Validate() != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "contact preference must be everyone, shared_channel or nobody")
		return
	}
	prefs, err := s.store.SetDMPreferences(r.Context(), caller.ID, req, s.now())
	switch {
	case errors.Is(err, store.ErrDMNoStanding):
		writeError(w, http.StatusForbidden, errForbidden.Code, "direct messages are for people")
	case err != nil:
		slog.ErrorContext(r.Context(), "dms: write contact preference failed", "error", err)
		writeInternalError(w)
	default:
		writeJSON(w, http.StatusOK, prefs)
	}
}

func (s *Server) handleGetDMServerSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := dmCaller(w, r); !ok {
		return
	}
	settings, err := s.store.DMServerSettings(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "dms: read server settings failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handlePutDMServerSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := dmCaller(w, r)
	if !ok {
		return
	}
	var req dmServerSettingsBody
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "dms_enabled must be a boolean")
		return
	}
	// The store rechecks the permission and audits changes under the write lock.
	changed, err := s.store.SetDMServerSettings(ctx, auditActor(ctx), caller.ID, req.DMServerSettingsV1, s.now())
	var denied *store.PermissionError
	switch {
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, denied.Reason, denied.Permission)
	case err != nil:
		slog.ErrorContext(ctx, "dms: write server settings failed", "error", err)
		writeInternalError(w)
	default:
		// Committed: whoever hears of it reads the new state. A repeat changed
		// nothing and tells nobody.
		if changed {
			s.person.notifyAllDMSettingsChanged()
		}
		writeJSON(w, http.StatusOK, req.DMServerSettingsV1)
	}
}

func (s *Server) handlePutDMPermission(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := dmCaller(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	var req dmPermissionBody
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "dm_allowed must be a boolean")
		return
	}
	// The setter rechecks manage_members and owner protection and revokes
	// any held private call when the switch turns off.
	changed, err := s.store.SetDMAllowed(ctx, auditActor(ctx), caller.ID, id, req.DMAllowed, s.now())
	var denied *store.PermissionError
	switch {
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, denied.Reason, denied.Permission)
	case errors.Is(err, store.ErrOwnerProtected):
		s.denyForbidden(w, r, caller, "forbidden", "only an owner may act on an owner")
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
	case errors.Is(err, store.ErrNotAPerson):
		writeError(w, http.StatusConflict, schema.ErrorCodeNotAPerson, "direct messages are for people")
	case err != nil:
		slog.ErrorContext(ctx, "dms: set principal permission failed", "principal", id, "error", err)
		writeInternalError(w)
	default:
		// Committed, as above; this one concerns only the person named.
		if changed {
			s.person.notifyDMSettingsChanged(id)
		}
		writeJSON(w, http.StatusOK, schema.DMPermissionResponseV1{PrincipalID: id, DMAllowed: req.DMAllowed, Changed: changed})
	}
}

// dmPermissionBody requires an explicit dm_allowed so an omitted or null
// field cannot switch a person's DMs off.
type dmPermissionBody struct {
	schema.DMPermissionRequestV1
}

func (b *dmPermissionBody) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if value, ok := fields["dm_allowed"]; !ok || bytes.Equal(value, []byte("null")) {
		return errors.New("dm_allowed is required")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(&b.DMPermissionRequestV1)
}

// A replacement must supply dms_enabled explicitly. A missing or null field
// would otherwise decode to false and turn off DMs.
type dmServerSettingsBody struct {
	schema.DMServerSettingsV1
}

func (b *dmServerSettingsBody) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if value, ok := fields["dms_enabled"]; !ok || bytes.Equal(value, []byte("null")) {
		return errors.New("dms_enabled is required")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(&b.DMServerSettingsV1)
}
