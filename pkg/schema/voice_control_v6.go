package schema

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Version 6 of the managed voice-helper control protocol (issue #3576; Nick's
// sign-off of 2026-12-29 is on the issue). A v6 session is a v5 session in
// which the owner says how loud each person's voice is played: one more
// command, set_volumes, and nothing else.
//
//   - set_volumes sets how loud the named people's voices are played, in
//     percent of what they send: 0 is silence, 100 is as sent. A person no
//     line named is played as sent. Each entry replaces what that person had;
//     a person a line does not name keeps what they had.
//   - A volume belongs to the session, not to a track or a connection. It
//     holds for a person who is not in the room yet, for one who leaves and
//     comes back, and across the helper's reconnects. The helper never reads
//     a volume from the server: the owner sends it.
//   - In a v6 session the helper plays nobody until it has read the first
//     set_volumes with more false. So a person turned down before the call is
//     never heard at another volume at its start, however slowly the owner
//     writes. An owner that has nobody to turn down sends an empty list.
//   - It is the person's voice only. The sound of their screen share has its
//     own volume and mute (the rule of #3575), and set_volumes leaves it
//     alone.
//
// A line carries a list, not one person: the server keeps up to
// MaxVoiceVolumes people, the owner has VoiceControlMaxInFlight commands
// unanswered at most, and the helper plays nobody until it has them all. The
// list is bounded so that the line fits in VoiceControlMaxLineBytes whatever
// the ids are, and more says that the next set_volumes belongs with this one.
//
// Every other message is v5's, with v6's name in its schema field.
// Negotiation is v5's: the hello is v1's and offers every version the helper
// speaks, and v6 is used only when the helper offers it and the owner writes
// its start in v6. v1 to v5 are published and do not change. The fixtures are
// in testdata/voice-control-v6/.
//
// Who is turned down, and how far, is private to the person: neither side
// logs a principal id or a volume of a set_volumes.

// VoiceControlSchemaV6 is the versioned name every v6 message but the hello
// carries in its schema field. The hello is always v1 (VoiceControlHelloV1).
const VoiceControlSchemaV6 = "conch.voice_control.v6"

// VoiceControlMaxVolumesPerLine is the most people one set_volumes names.
// With every id at its longest, a line of that many still fits in
// VoiceControlMaxLineBytes.
const VoiceControlMaxVolumesPerLine = 64

// VoiceControlCommandKindV6 is the kind of the command v6 adds. The kinds v6
// carries over are VoiceControlCommandKindV4's.
type VoiceControlCommandKindV6 string

// VoiceControlCommandV6SetVolumes sets how loud people's voices are played.
const VoiceControlCommandV6SetVolumes VoiceControlCommandKindV6 = "set_volumes"

// Valid reports whether k is the kind v6 adds.
func (k VoiceControlCommandKindV6) Valid() bool {
	switch k {
	case VoiceControlCommandV6SetVolumes:
		return true
	}
	return false
}

// VoiceControlVolumeV6 is how loud one person's voice is played.
type VoiceControlVolumeV6 struct {
	// PrincipalID is the person, 1 to VoiceControlMaxID. They need not be in
	// the room.
	PrincipalID int64 `json:"principal_id"`
	// VolumePercent is 0 (silence) to MaxVoiceVolumePercent (as sent).
	VolumePercent int64 `json:"volume_percent"`
}

// VoiceControlSetVolumesV6 sets how loud the named people's voices are played
// (owner to helper). The helper answers it with an ack; no state follows, as
// nothing in the state says it.
type VoiceControlSetVolumesV6 struct {
	Schema string                    `json:"schema"`
	Kind   VoiceControlCommandKindV6 `json:"kind"`
	ID     int64                     `json:"id"`
	// Volumes names each person once, at most VoiceControlMaxVolumesPerLine.
	// Always a JSON array, empty when nobody is turned down.
	Volumes []VoiceControlVolumeV6 `json:"volumes"`
	// More is true when the next set_volumes belongs with this one. Until the
	// first with More false, the helper plays nobody.
	More bool `json:"more"`
}

func (VoiceControlSetVolumesV6) voiceControlMessage() {}

// Validate checks the head, the bound of the list, and each entry: an id and
// a volume in range, and nobody named twice. No error repeats an id or a
// volume.
func (c VoiceControlSetVolumesV6) Validate() error {
	if c.Schema != VoiceControlSchemaV6 {
		return fmt.Errorf("schema: voice control schema must be %q, got %q", VoiceControlSchemaV6, c.Schema)
	}
	if c.Kind != VoiceControlCommandV6SetVolumes {
		return fmt.Errorf("schema: voice control command kind must be %q, got %q", VoiceControlCommandV6SetVolumes, c.Kind)
	}
	if err := validateVoiceControlID(c.ID); err != nil {
		return err
	}
	if c.Volumes == nil {
		return errors.New("schema: voice control set_volumes needs volumes")
	}
	if len(c.Volumes) > VoiceControlMaxVolumesPerLine {
		return fmt.Errorf("schema: voice control set_volumes names at most %d people", VoiceControlMaxVolumesPerLine)
	}
	named := make(map[int64]bool, len(c.Volumes))
	for i, v := range c.Volumes {
		if v.PrincipalID < 1 || v.PrincipalID > VoiceControlMaxID {
			return fmt.Errorf("schema: voice control set_volumes entry %d principal_id must be 1 to %d", i, int64(VoiceControlMaxID))
		}
		if v.VolumePercent < 0 || v.VolumePercent > MaxVoiceVolumePercent {
			return fmt.Errorf("schema: voice control set_volumes entry %d volume_percent must be 0 to %d", i, MaxVoiceVolumePercent)
		}
		if named[v.PrincipalID] {
			return fmt.Errorf("schema: voice control set_volumes entry %d names a person twice", i)
		}
		named[v.PrincipalID] = true
	}
	return nil
}

// VoiceControlCommandV6 is one v6 command as ParseVoiceControlCommandV6 read
// it: either SetVolumes, or Carried holding the command v6 carries over from
// v5 (with an older name in its Schema field: the body and its rules are
// theirs). It is not a wire shape.
type VoiceControlCommandV6 struct {
	Carried    VoiceControlCommandV5
	SetVolumes *VoiceControlSetVolumesV6
}

// Kind is the kind of the command held, as the line has it.
func (c VoiceControlCommandV6) Kind() string {
	if c.SetVolumes != nil {
		return string(c.SetVolumes.Kind)
	}
	return string(c.Carried.Kind())
}

// ID is the id of the command held, or 0 if none is.
func (c VoiceControlCommandV6) ID() int64 {
	if c.SetVolumes != nil {
		return c.SetVolumes.ID
	}
	return c.Carried.ID()
}

// ParseVoiceControlCommandV6 reads one v6 command line, without its line
// feed, with the framing rules and the order of refusals of
// ParseVoiceControlCommandV5. A line of any other version is unknown_schema.
// In an entry of volumes a field this version does not declare is ignored, as
// in the line itself; a field given twice there is invalid.
func ParseVoiceControlCommandV6(line []byte) (VoiceControlCommandV6, error) {
	fields, err := decodeVoiceControlObject(line)
	if err != nil {
		return VoiceControlCommandV6{}, err
	}
	if err := checkVoiceControlSchemaIs(fields, VoiceControlSchemaV6); err != nil {
		return VoiceControlCommandV6{}, err
	}
	if kind, _ := fieldString(fields, "kind"); kind != string(VoiceControlCommandV6SetVolumes) {
		carried, err := parseVoiceControlCommandV5Fields(fields)
		if err != nil {
			return VoiceControlCommandV6{}, err
		}
		return VoiceControlCommandV6{Carried: carried}, nil
	}
	id, ok := fieldInt(fields, "id")
	if !ok || validateVoiceControlID(id) != nil {
		return VoiceControlCommandV6{}, voiceControlErr(VoiceControlErrorInvalid, 0, "id must be an integer from 1 to %d", int64(VoiceControlMaxID))
	}
	r := fieldReader{fields: fields}
	c := &VoiceControlSetVolumesV6{
		Schema: VoiceControlSchemaV6, Kind: VoiceControlCommandV6SetVolumes, ID: id,
		Volumes: readVoiceControlVolumesV6(&r), More: r.bool("more"),
	}
	if r.missing != "" {
		return VoiceControlCommandV6{}, voiceControlErr(VoiceControlErrorInvalid, id, "%s needs %s of the right type", c.Kind, r.missing)
	}
	if err := c.Validate(); err != nil {
		return VoiceControlCommandV6{}, &VoiceControlError{Code: VoiceControlErrorInvalid, ID: id, detail: err.Error()}
	}
	return VoiceControlCommandV6{SetVolumes: c}, nil
}

// readVoiceControlVolumesV6 takes volumes out of a set_volumes, and notes the
// field that is missing or of the wrong type.
func readVoiceControlVolumesV6(r *fieldReader) []VoiceControlVolumeV6 {
	var raw []json.RawMessage
	if !r.take("volumes", &raw, true) {
		return nil
	}
	volumes := make([]VoiceControlVolumeV6, 0, len(raw))
	for _, entry := range raw {
		fields, err := decodeVoiceControlObject(entry)
		if err != nil {
			if r.missing == "" {
				r.missing = "volumes"
			}
			return nil
		}
		nested := fieldReader{fields: fields}
		volumes = append(volumes, VoiceControlVolumeV6{
			PrincipalID: nested.int("principal_id"), VolumePercent: nested.int("volume_percent"),
		})
		if nested.missing != "" {
			if r.missing == "" {
				r.missing = "volumes." + nested.missing
			}
			return nil
		}
	}
	return volumes
}

// ParseVoiceControlEventV6 reads one v6 event line, without its line feed,
// with the rules of ParseVoiceControlEventV5: v6 adds no event, so the value
// is v5's, with an older name in its Schema field. A line of any other
// version is unknown_schema; a hello in v6 is invalid.
func ParseVoiceControlEventV6(line []byte) (VoiceControlEventV5, error) {
	fields, err := decodeVoiceControlObject(line)
	if err != nil {
		return VoiceControlEventV5{}, err
	}
	if err := checkVoiceControlSchemaIs(fields, VoiceControlSchemaV6); err != nil {
		return VoiceControlEventV5{}, err
	}
	return parseVoiceControlEventV5Fields(fields)
}
