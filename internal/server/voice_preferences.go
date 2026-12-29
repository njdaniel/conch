package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Personal voice preferences (issue #2630,
// docs/design/voice-control-plane.md §14).
//
//	GET /v1/voice/preferences   the caller's document
//	PUT /v1/voice/preferences   replace it; the answer is what is stored
//
// The document says how loud each other participant plays for the caller,
// zero being a mute. It is the calling principal's own: no route names an
// owner, so no caller, operator or owner of the server included, can read or
// change another's with their own credential. It is a preference and not
// enforcement: no session, grant, presence document, occupancy count or
// frame differs because of it, so nothing here tells the participant named
// anything. They read a document of their own, and that is all.
//
// The routes are for people with a full, self-made credential. An act-as
// credential is refused with 403 own_sign_in_required. An agent needs
// voice.join in its manifest (issue #3242), without which it is refused as on
// every voice route, 403 forbidden and audited, and then a credential it made
// itself, as a person does; a guest gets 403 guest_not_allowed (membersOnly,
// in routes.go; a guest is short-lived and keeps no preferences); a request
// with no credential is 401; and with authentication off there is no principal to
// hold a document, which is 400 voice_requires_auth, as voice is everywhere.
// Holding use_voice is not asked: the document is the person's own data
// whether or not they may join a room today, and a client reads it once on
// sign-in without having to know.
//
// A participant's id is stored as given and never looked up, on the rule of
// the notification preferences' muted list (mobile-notifications.md §5.5): a
// PUT that checked would be one more place where "not yours" and "nobody"
// must answer alike, for nothing. So an id that is nobody, a hidden
// principal or someone the caller cannot see is kept and answered exactly
// like any other, and neither route is a probe for who exists. The one id
// refused is the caller's own (400): nobody hears themself.
//
// The routes are not previewable, not in the admin catalog, and ask for no
// recent authentication. Successful reads and writes add no audit row, and
// nothing here logs whom anyone mutes. Each has a limit of its own
// (voice_preference_limits.go), spent before the store is touched.

// voicePreferenceCaller is the check both routes start with: a verified
// person, or an agent with voice.join, with a self-made credential. It writes
// the response and returns false when the request must stop.
func (s *Server) voicePreferenceCaller(w http.ResponseWriter, r *http.Request) (store.Principal, int64, bool) {
	ctx := r.Context()
	caller, ok := callerFrom(ctx)
	if !ok {
		// Authentication is off: there is no principal to hold a document.
		// The answer is the voice routes'.
		writeError(w, http.StatusBadRequest, schema.ErrorCodeVoiceRequiresAuth, "voice requires authentication")
		return store.Principal{}, 0, false
	}
	// An agent needs voice.join (issue #3242): one that never joins has
	// nothing to set. No channel is named, so no grant in one is asked, as a
	// person's use_voice is not.
	if caller.Kind != store.PrincipalHuman && !s.agentPreferencesAdmitted(w, r, caller) {
		return store.Principal{}, 0, false
	}
	credentialID, ok := credentialIDFrom(ctx)
	if !ok {
		writeError(w, http.StatusBadRequest, schema.ErrorCodeVoiceRequiresAuth, "voice requires authentication")
		return store.Principal{}, 0, false
	}
	selfMade, err := s.requestCredentialSelfMade(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "voice preferences: read credential failed", "error", err)
		writeInternalError(w)
		return store.Principal{}, 0, false
	}
	if !selfMade {
		s.refuseCredentialMadeByAnother(w, r, caller)
		return store.Principal{}, 0, false
	}
	return caller, credentialID, true
}

// handleGetVoicePreferences serves GET /v1/voice/preferences: the caller's
// document, ascending by principal id; the default, an empty list, for a
// caller who has set nothing.
func (s *Server) handleGetVoicePreferences(w http.ResponseWriter, r *http.Request) {
	caller, credentialID, ok := s.voicePreferenceCaller(w, r)
	if !ok || !s.takeVoicePreferenceReadToken(w, credentialID) {
		return
	}
	prefs, err := s.store.VoicePreferences(r.Context(), caller.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "voice preferences: read failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

// handlePutVoicePreferences serves PUT /v1/voice/preferences: the body
// replaces the whole document, and the answer is what is stored, normalised
// (an entry at full volume is not kept, and the rest are in id order). A
// body that is not a valid document is 400 with nothing stored: one that
// leaves volumes out or null, holds more than schema.MaxVoiceVolumes
// entries, names a participant twice, carries a volume out of range or a
// field the schema does not have, or names the caller.
func (s *Server) handlePutVoicePreferences(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := s.voicePreferenceCaller(w, r)
	if !ok {
		return
	}
	var raw json.RawMessage
	if err := decodeJSONBody(w, r, &raw); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be one JSON object with volumes, a list of {principal_id, volume_percent, unmute_percent?}")
		return
	}
	req, err := schema.DecodeVoicePreferencesPut(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	// Validate, then store: the store normalises and writes. The message is
	// the schema's and names only what the request itself held.
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	// Checked here as well as in the store, so that the refusal spends no
	// write.
	for _, v := range req.Volumes {
		if v.PrincipalID == caller.ID {
			writeVoiceVolumeSelf(w)
			return
		}
	}
	// Spent after the body is known to be valid, so a malformed request
	// spends nothing; still before the store is touched.
	if !s.takeVoicePreferenceWriteToken(w, caller.ID) {
		return
	}
	prefs, err := s.store.SetVoicePreferences(ctx, caller.ID, req, s.now())
	switch {
	case errors.Is(err, store.ErrVoiceVolumeSelf):
		writeVoiceVolumeSelf(w)
		return
	case err != nil:
		slog.ErrorContext(ctx, "voice preferences: write failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

// writeVoiceVolumeSelf refuses a document that names the caller.
func writeVoiceVolumeSelf(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "invalid_request", "volumes must not name you: you do not hear yourself in voice")
}
