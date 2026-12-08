package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Personal voice preferences (issue #2630; docs/design/voice-control-plane.md
// §14). A person keeps, for themself alone, how loud each other participant
// plays in voice. An entry at zero is a mute: that participant is silent for
// the person who set it and for nobody else. It is a preference, not
// enforcement: it changes what the owner's own clients play, the server
// routes no audio differently because of it, and nothing tells the
// participant named.
//
//	GET /v1/voice/preferences   -> VoicePreferencesV1
//	PUT /v1/voice/preferences      VoicePreferencesV1 -> VoicePreferencesV1
//
// The document belongs to one principal, who reads and writes it through a
// self-made sign-in. No route takes an owner, so no caller can name another's.
// A PUT replaces the whole document and answers what is now stored.
//
// A volume is a whole number of percent, 0 to MaxVoiceVolumePercent, not a
// fraction: every client, and the server's table, then compare and store the
// same value exactly. A client that plays through a gain of 0 to 1 divides by
// MaxVoiceVolumePercent.
//
// These are new types; nothing published changes (additive, no version bump).
// They are REST bodies, versioned by the V1 type suffix, and carry no
// schema-name field.

// MaxVoiceVolumes is how many participants one person's voice preferences may
// name. A PUT of a longer list is refused whole (HTTP 400 invalid_request),
// before anything is stored.
const MaxVoiceVolumes = 500

// MaxVoiceVolumePercent is full volume, and what a participant with no entry
// plays at.
const MaxVoiceVolumePercent = 100

// Principal IDs in a voice preferences document must round-trip through JSON
// numbers in JavaScript.
const maxVoiceVolumePrincipalID = 1<<53 - 1

// VoiceVolumeV1 is one entry of a person's voice preferences: how loud one
// other participant, a person or an agent, plays for them.
type VoiceVolumeV1 struct {
	// PrincipalID is the participant the entry is about. The server stores
	// it as given and never looks it up, so an id that is nobody, or
	// somebody the owner cannot see, is kept and answered exactly like any
	// other: a PUT is no probe for who exists. It is a positive safe integer
	// in JavaScript.
	PrincipalID int64 `json:"principal_id"`
	// VolumePercent is how loud they play: 0 is muted, and
	// MaxVoiceVolumePercent is full volume. It is required and cannot be null.
	VolumePercent int `json:"volume_percent"`
	// UnmutePercent is the volume an Unmute returns to. It is carried only
	// by a muted entry (VolumePercent 0) and is omitted when that is full
	// volume, so a mute made on one device is undone exactly on another. A
	// client that ignores it unmutes to full volume and plays nothing
	// wrongly meanwhile: what plays is VolumePercent alone. On input an
	// explicitly supplied value must be a whole number from 1 to 100.
	UnmutePercent int `json:"unmute_percent,omitempty"`
}

// decodeVoiceVolume distinguishes an omitted unmute_percent from a supplied
// value and requires volume_percent even when it is zero.
func decodeVoiceVolume(data []byte) (VoiceVolumeV1, error) {
	var entry VoiceVolumeV1
	var volume *int
	var unmute json.RawMessage
	if err := decodeVoicePreferenceFields(data, map[string]any{
		"principal_id":   &entry.PrincipalID,
		"volume_percent": &volume,
		"unmute_percent": &unmute,
	}); err != nil {
		return VoiceVolumeV1{}, err
	}
	if volume == nil {
		return VoiceVolumeV1{}, errors.New("schema: voice volume volume_percent is required and cannot be null")
	}
	entry.VolumePercent = *volume
	if unmute != nil {
		if err := json.Unmarshal(unmute, &entry.UnmutePercent); err != nil {
			return VoiceVolumeV1{}, err
		}
		// A supplied null decodes to zero too. Zero represents omission only
		// in the Go value, not on the wire.
		if entry.UnmutePercent == 0 {
			return VoiceVolumeV1{}, fmt.Errorf("schema: voice volume unmute_percent must be between 1 and %d when present", MaxVoiceVolumePercent)
		}
	}
	return entry, nil
}

// Muted reports whether the entry silences its participant.
func (v VoiceVolumeV1) Muted() bool { return v.VolumePercent == 0 }

// Validate reports whether the entry is well-formed.
func (v VoiceVolumeV1) Validate() error {
	if v.PrincipalID <= 0 {
		return errors.New("schema: voice volume principal_id must be positive")
	}
	if v.PrincipalID > maxVoiceVolumePrincipalID {
		return fmt.Errorf("schema: voice volume principal_id must be at most %d", maxVoiceVolumePrincipalID)
	}
	if v.VolumePercent < 0 || v.VolumePercent > MaxVoiceVolumePercent {
		return fmt.Errorf("schema: voice volume volume_percent must be between 0 and %d", MaxVoiceVolumePercent)
	}
	if v.UnmutePercent < 0 || v.UnmutePercent > MaxVoiceVolumePercent {
		return fmt.Errorf("schema: voice volume unmute_percent must be between 1 and %d when present", MaxVoiceVolumePercent)
	}
	if v.UnmutePercent != 0 && !v.Muted() {
		return errors.New("schema: voice volume unmute_percent belongs to a muted entry (volume_percent 0) only")
	}
	return nil
}

// VoicePreferencesV1 is a person's voice preferences: the response to GET
// /v1/voice/preferences, and both the request and the response of PUT.
//
// What the server answers is normalised: an entry at full volume is the
// default and is not kept, an UnmutePercent of full volume is omitted, and
// the entries are in ascending PrincipalID order. A request may carry them in
// any order, and may name full volume to clear an entry (leaving the entry
// out does the same).
type VoicePreferencesV1 struct {
	// Volumes is one entry per participant the owner has turned down or
	// muted; never null. Everyone else plays at full volume.
	Volumes []VoiceVolumeV1 `json:"volumes"`
}

// DecodeVoicePreferencesPut reads a replacement document, rejecting duplicate
// or unknown fields and checking which entry fields were supplied. Call
// Validate on the result to check the list and the decoded values.
func DecodeVoicePreferencesPut(data []byte) (VoicePreferencesV1, error) {
	var volumes []json.RawMessage
	if err := decodeVoicePreferenceFields(data, map[string]any{"volumes": &volumes}); err != nil {
		return VoicePreferencesV1{}, err
	}
	if volumes == nil {
		return VoicePreferencesV1{}, nil
	}
	prefs := VoicePreferencesV1{Volumes: make([]VoiceVolumeV1, len(volumes))}
	for i, raw := range volumes {
		volume, err := decodeVoiceVolume(raw)
		if err != nil {
			return VoicePreferencesV1{}, fmt.Errorf("schema: voice preferences volumes[%d]: %w", i, err)
		}
		prefs.Volumes[i] = volume
	}
	return prefs, nil
}

// decodeVoicePreferenceFields reads one object and consumes each exact field
// name once.
func decodeVoicePreferenceFields(data []byte, fields map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("schema: voice preferences expected a JSON object")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		dst, ok := fields[key]
		if !ok {
			return fmt.Errorf("schema: voice preferences unexpected or duplicate field %q", key)
		}
		if err := dec.Decode(dst); err != nil {
			return err
		}
		delete(fields, key)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("schema: voice preferences expected exactly one JSON object")
	}
	return nil
}

// DefaultVoicePreferences is what a person who has set nothing has: everyone
// at full volume.
func DefaultVoicePreferences() VoicePreferencesV1 {
	return VoicePreferencesV1{Volumes: []VoiceVolumeV1{}}
}

// Validate reports whether the document is well-formed: the list present and
// within MaxVoiceVolumes, each entry valid, and no participant twice.
func (p VoicePreferencesV1) Validate() error {
	if p.Volumes == nil {
		return errors.New("schema: voice preferences volumes must be a list, not null or missing")
	}
	if len(p.Volumes) > MaxVoiceVolumes {
		return fmt.Errorf("schema: voice preferences volumes holds %d entries, over the limit %d", len(p.Volumes), MaxVoiceVolumes)
	}
	seen := make(map[int64]struct{}, len(p.Volumes))
	for i, v := range p.Volumes {
		if err := v.Validate(); err != nil {
			return fmt.Errorf("schema: voice preferences volumes[%d]: %w", i, err)
		}
		if _, dup := seen[v.PrincipalID]; dup {
			return fmt.Errorf("schema: voice preferences volumes[%d]: principal %d is listed twice", i, v.PrincipalID)
		}
		seen[v.PrincipalID] = struct{}{}
	}
	return nil
}
