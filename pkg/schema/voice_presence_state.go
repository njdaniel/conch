package schema

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// VoicePresenceStateV1 is the body of PUT /v1/channels/{channel}/voice/presence-state.
// It replaces both controls for the authenticated caller's connection.
// ParticipantSID is the LiveKit ID from the client's own media connection.
// Revision increases on each update, starting at 1 for a new connection.
// An omitted control is false. The request names no principal or audience and
// carries no claim about microphone activity.
type VoicePresenceStateV1 struct {
	ParticipantSID string `json:"participant_sid"`
	Revision       int64  `json:"revision"`
	Muted          bool   `json:"muted,omitempty"`
	Deafened       bool   `json:"deafened,omitempty"`
}

func (s VoicePresenceStateV1) Validate() error {
	if strings.TrimSpace(s.ParticipantSID) == "" {
		return errors.New("schema: voice presence state participant_sid is required")
	}
	if s.Revision <= 0 || s.Revision > 1<<53-1 {
		return errors.New("schema: voice presence state revision must be a positive safe integer")
	}
	return nil
}

// presenceStateBool distinguishes an omitted control from a JSON null.
type presenceStateBool bool

func (b *presenceStateBool) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("schema: voice presence state controls must be booleans")
	}
	return json.Unmarshal(data, (*bool)(b))
}

// DecodeVoicePresenceStateV1 reads exactly one update with all fields declared
// by its schema. In particular, a caller cannot name another principal.
func DecodeVoicePresenceStateV1(r io.Reader) (VoicePresenceStateV1, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var state VoicePresenceStateV1
	wire := struct {
		*VoicePresenceStateV1
		Muted    presenceStateBool `json:"muted"`
		Deafened presenceStateBool `json:"deafened"`
	}{VoicePresenceStateV1: &state}
	if err := dec.Decode(&wire); err != nil {
		return VoicePresenceStateV1{}, err
	}
	state.Muted, state.Deafened = bool(wire.Muted), bool(wire.Deafened)
	var extra json.RawMessage
	switch err := dec.Decode(&extra); {
	case err == nil:
		return VoicePresenceStateV1{}, errors.New("schema: voice presence state body must contain one JSON object")
	case !errors.Is(err, io.EOF):
		return VoicePresenceStateV1{}, err
	}
	if err := state.Validate(); err != nil {
		return VoicePresenceStateV1{}, err
	}
	return state, nil
}
