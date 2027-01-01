package schema

import (
	"errors"
	"fmt"
	"strings"
)

// Temporary voice rooms (Permissions V2 B3, issue #3231;
// docs/design/permissions-v2/03-design.md §6 and §11 "B3"). A lobby is a
// public voice channel a manage_channels holder marks; a member holding
// create_temporary_rooms makes a room from it, which lasts until it is
// empty. This file is the wire contract only: every shape here is additive
// and versioned by its V1 suffix, and no published fixture changes. The
// settings and the lobby fields are read and written from issue #3233; no
// server makes a room yet (issue #3234).
//
// Where the quotas live (decision D-B3-2): in the limits block, as the four
// PermissionLimit values of permission_limits.go, not here. The settings
// keep only the feature switch and the grace period.

// TemporaryRoomAccess says who may join a temporary room (03 §6.4). The
// room owner chooses it. The vocabulary is closed on the server and
// client-tolerant.
type TemporaryRoomAccess string

const (
	// TemporaryRoomMemberVisible: stored as a public channel; anyone who may
	// join the lobby may join the room.
	TemporaryRoomMemberVisible TemporaryRoomAccess = "member_visible"
	// TemporaryRoomInviteOnly: stored as a private channel; only the people
	// the room owner (or a manage_channels holder) added may join, and to
	// anyone else the room does not exist.
	TemporaryRoomInviteOnly TemporaryRoomAccess = "invite_only"
)

// Valid reports whether a is a known access.
func (a TemporaryRoomAccess) Valid() bool {
	switch a {
	case TemporaryRoomMemberVisible, TemporaryRoomInviteOnly:
		return true
	default:
		return false
	}
}

// TemporaryRoomOwnerChangeReason is why a temporary room's owner changed
// (03 §6.5): the reason of a temporary_room_owner_changed audit row. The
// vocabulary is closed and client-tolerant.
type TemporaryRoomOwnerChangeReason string

const (
	// TemporaryRoomOwnerLeft: the owner was out of the room longer than the
	// grace period and others remained.
	TemporaryRoomOwnerLeft TemporaryRoomOwnerChangeReason = "owner_left"
	// TemporaryRoomOwnerIneligible: the owner lost eligibility while in the
	// room (a cell or the voice brake turned off, demotion, disable, hide).
	TemporaryRoomOwnerIneligible TemporaryRoomOwnerChangeReason = "owner_ineligible"
	// TemporaryRoomOwnerBanned: a ban on the lobby or the room took the
	// owner out.
	TemporaryRoomOwnerBanned TemporaryRoomOwnerChangeReason = "owner_banned"
	// TemporaryRoomOwnerReassigned: a manage_channels holder or a lobby
	// manager gave the room to another participant.
	TemporaryRoomOwnerReassigned TemporaryRoomOwnerChangeReason = "reassigned"
	// TemporaryRoomOwnerNoneEligible: no participant was eligible, so the
	// room became ownerless.
	TemporaryRoomOwnerNoneEligible TemporaryRoomOwnerChangeReason = "none_eligible"
	// TemporaryRoomOwnerFilled: an ownerless room got an owner again, as the
	// eligible set changed.
	TemporaryRoomOwnerFilled TemporaryRoomOwnerChangeReason = "filled"
)

// Valid reports whether r is a known reason.
func (r TemporaryRoomOwnerChangeReason) Valid() bool {
	switch r {
	case TemporaryRoomOwnerLeft, TemporaryRoomOwnerIneligible, TemporaryRoomOwnerBanned,
		TemporaryRoomOwnerReassigned, TemporaryRoomOwnerNoneEligible, TemporaryRoomOwnerFilled:
		return true
	default:
		return false
	}
}

// TemporaryRoomCloseReason is why a temporary room closed (03 §6.2, §6.3):
// the reason of a temporary_room_closed audit row. The vocabulary is closed
// and client-tolerant.
type TemporaryRoomCloseReason string

const (
	// TemporaryRoomCloseEmpty: nobody was in it for the grace period.
	TemporaryRoomCloseEmpty TemporaryRoomCloseReason = "empty"
	// TemporaryRoomCloseEnded: its owner, a lobby manager or a
	// manage_channels holder ended it early.
	TemporaryRoomCloseEnded TemporaryRoomCloseReason = "ended"
	// TemporaryRoomCloseFeatureOff: the feature was switched off, which
	// closes every live room.
	TemporaryRoomCloseFeatureOff TemporaryRoomCloseReason = "feature_off"
	// TemporaryRoomCloseReconciled: the server found a room left over from
	// before a restart.
	TemporaryRoomCloseReconciled TemporaryRoomCloseReason = "reconciled"
)

// Valid reports whether r is a known reason.
func (r TemporaryRoomCloseReason) Valid() bool {
	switch r {
	case TemporaryRoomCloseEmpty, TemporaryRoomCloseEnded, TemporaryRoomCloseFeatureOff, TemporaryRoomCloseReconciled:
		return true
	default:
		return false
	}
}

// The bounds of the temporary-room shapes.
const (
	// DefaultTemporaryRoomGraceSeconds is how long an empty room is kept
	// before it is deleted, when the settings name no other (03 §6.3).
	DefaultTemporaryRoomGraceSeconds = 60
	// MinTemporaryRoomGraceSeconds and MaxTemporaryRoomGraceSeconds bound
	// grace_seconds. The host may set a lower ceiling than the maximum.
	MinTemporaryRoomGraceSeconds = 1
	MaxTemporaryRoomGraceSeconds = 600
	// MaxTemporaryRoomNameLength is the longest name, or name pattern, of a
	// temporary room, in characters: the channel name's.
	MaxTemporaryRoomNameLength = MaxChannelNameLength
	// TemporaryRoomMinCapacity is the smallest capacity of a room. The
	// largest is the temporary_room_max_capacity limit, and never more than
	// MaxPermissionLimitValue.
	TemporaryRoomMinCapacity = 1
)

// The wire names of the temporary-room error codes. The HTTP status of each
// is the route's.
const (
	// ErrorCodeTemporaryRoomsOff (HTTP 409): the feature switch
	// (TemporaryRoomSettingsV1.Enabled) is off, so no room can be made.
	ErrorCodeTemporaryRoomsOff = "temporary_rooms_off"
	// ErrorCodeTemporaryRoomQuota (HTTP 409): a quota of the limits block
	// (the four temporary_room* limits) is reached. The message names the
	// limit and its value.
	ErrorCodeTemporaryRoomQuota = "temporary_room_quota"
	// ErrorCodeRoomFull (HTTP 409): the room is at its capacity.
	ErrorCodeRoomFull = "room_full"
	// ErrorCodeTemporaryRoomNotAllowed (HTTP 409): the act is not one a
	// temporary room allows: making it a default channel, a link-request
	// or AI-admin approval channel, or archiving it as a room owner.
	ErrorCodeTemporaryRoomNotAllowed = "temporary_room_not_allowed"
	// ErrorCodeTemporaryRoomsLive (HTTP 409): a lobby cannot be made
	// private, archived or unmarked while any room spawned from it is live.
	// End the rooms first.
	ErrorCodeTemporaryRoomsLive = "temporary_rooms_live"
)

// The audit actions of temporary rooms (03 §6.3, §6.4; decision D-B3-4).
// The subject of each is the room's channel unless the action says
// otherwise; the details are the server's.
const (
	// AuditActionTemporaryRoomCreated: a room was made. Actor the creator;
	// the details name the lobby and the owner.
	AuditActionTemporaryRoomCreated = "temporary_room_created"
	// AuditActionTemporaryRoomOwnerChanged: the owner changed or the room
	// became ownerless. The details name the old and the new owner (or none)
	// and a TemporaryRoomOwnerChangeReason.
	AuditActionTemporaryRoomOwnerChanged = "temporary_room_owner_changed"
	// AuditActionTemporaryRoomAccessChanged: the access switched. The
	// details name both accesses (TemporaryRoomAccess) and the actor.
	AuditActionTemporaryRoomAccessChanged = "temporary_room_access_changed"
	// AuditActionTemporaryRoomClosed: a room closed. The details name a
	// TemporaryRoomCloseReason; the actor is system when the server closed it.
	AuditActionTemporaryRoomClosed = "temporary_room_closed"
	// AuditActionTemporaryRoomSettingsChanged: the temporary-room settings
	// were written.
	AuditActionTemporaryRoomSettingsChanged = "temporary_room_settings_changed"
	// AuditActionTemporaryRoomPurged: a closed room's messages were purged
	// at the end of their retention.
	AuditActionTemporaryRoomPurged = "temporary_room_purged"
	// AuditActionTemporaryRoomRead: a moderator read a closed room's
	// messages (GET /v1/temporary-rooms/{id}/messages).
	AuditActionTemporaryRoomRead = "temporary_room_read"
)

// TemporaryRoomSettingsV1 is the temporary-room policy of GET
// /v1/temporary-rooms/settings (read by any operator, written by
// change_server_settings). Enabled is the feature switch, false until an
// owner turns it on: switching it off closes every live room. GraceSeconds
// is how long an empty room is kept, from MinTemporaryRoomGraceSeconds to
// MaxTemporaryRoomGraceSeconds, 60 by default; the host may set a lower
// ceiling. The quotas are not here: they are limits (LimitTemporaryRoomsAtOnce
// and the other three).
//
// Two optional fields say what the settings do on this server (issue #3258).
// Neither is a setting: a write names neither.
//
//   - Available is true when this version of the server can make rooms at all.
//     Absent, it cannot, whatever Enabled says, and a page offers no switch
//     that would do nothing. A server from before the field makes none.
//   - RoomsOpen is how many temporary rooms are open now, which switching the
//     feature off would close. Absent, the reader was not told: only a holder
//     of change_server_settings is, on a server that can make rooms.
type TemporaryRoomSettingsV1 struct {
	Enabled      bool   `json:"enabled"`
	GraceSeconds int64  `json:"grace_seconds"`
	Available    bool   `json:"available,omitempty"`
	RoomsOpen    *int64 `json:"rooms_open,omitempty"`
}

// Validate reports whether GraceSeconds is within its bounds and RoomsOpen,
// when given, is not negative. Whether the grace period is within the host's
// ceiling is the server's to decide.
func (s TemporaryRoomSettingsV1) Validate() error {
	if s.RoomsOpen != nil && *s.RoomsOpen < 0 {
		return fmt.Errorf("schema: temporary room rooms_open must not be negative, got %d", *s.RoomsOpen)
	}
	return validateTemporaryRoomGrace(s.GraceSeconds)
}

// PutTemporaryRoomSettingsRequestV1 is the body of PUT
// /v1/temporary-rooms/settings: the fields to change; one left out keeps its
// value. At least one must be present.
type PutTemporaryRoomSettingsRequestV1 struct {
	Enabled      *bool  `json:"enabled,omitempty"`
	GraceSeconds *int64 `json:"grace_seconds,omitempty"`
}

// Validate reports whether the request changes something and grace_seconds,
// when given, is within its bounds.
func (r PutTemporaryRoomSettingsRequestV1) Validate() error {
	if r.Enabled == nil && r.GraceSeconds == nil {
		return errors.New("schema: the request changes no temporary-room setting")
	}
	if r.GraceSeconds != nil {
		return validateTemporaryRoomGrace(*r.GraceSeconds)
	}
	return nil
}

func validateTemporaryRoomGrace(g int64) error {
	if g < MinTemporaryRoomGraceSeconds || g > MaxTemporaryRoomGraceSeconds {
		return fmt.Errorf("schema: temporary room grace_seconds must be from %d to %d", MinTemporaryRoomGraceSeconds, MaxTemporaryRoomGraceSeconds)
	}
	return nil
}

// TemporaryRoomTemplateV1 is the template a lobby carries (03 §6.2): what a
// room made from it starts as. Every field is optional; one left out leaves
// the server's own default.
//
//   - NamePattern is the name a room gets when its creator names none, for
//     example "{owner}'s room". It is held to the channel name rule and
//     MaxTemporaryRoomNameLength. How the server fills a placeholder is the
//     server's.
//   - DefaultCapacity is the room's capacity when its creator names none,
//     from TemporaryRoomMinCapacity; it is never above the
//     temporary_room_max_capacity limit.
//   - DefaultAccess is the room's access when its creator names none.
//
// In a ChannelSettingsRequestV1 an empty template (no field) clears it.
type TemporaryRoomTemplateV1 struct {
	NamePattern     string              `json:"name_pattern,omitempty"`
	DefaultCapacity *int64              `json:"default_capacity,omitempty"`
	DefaultAccess   TemporaryRoomAccess `json:"default_access,omitempty"`
}

// Validate reports whether each field present is well-formed.
func (t TemporaryRoomTemplateV1) Validate() error {
	if t.NamePattern != "" {
		if strings.TrimSpace(t.NamePattern) == "" {
			return errors.New("schema: temporary room name_pattern must not be blank")
		}
		if err := ValidateDisplayName("temporary room name_pattern", t.NamePattern, MaxTemporaryRoomNameLength); err != nil {
			return err
		}
	}
	if err := validateTemporaryRoomCapacity("default_capacity", t.DefaultCapacity); err != nil {
		return err
	}
	return validateTemporaryRoomAccess(t.DefaultAccess)
}

func validateTemporaryRoomCapacity(field string, c *int64) error {
	if c != nil && (*c < TemporaryRoomMinCapacity || *c > MaxPermissionLimitValue) {
		return fmt.Errorf("schema: temporary room %s must be from %d to %d", field, TemporaryRoomMinCapacity, MaxPermissionLimitValue)
	}
	return nil
}

// validateTemporaryRoomAccess accepts the empty (absent) access and every
// known one.
func validateTemporaryRoomAccess(a TemporaryRoomAccess) error {
	if a != "" && !a.Valid() {
		return fmt.Errorf("schema: temporary room access must be one of: %s", strings.Join(Vocabularies["TemporaryRoomAccess"], ", "))
	}
	return nil
}

func validateTemporaryRoomName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("schema: temporary room name must not be blank")
	}
	return ValidateDisplayName("temporary room name", name, MaxTemporaryRoomNameLength)
}

// CreateTemporaryRoomRequestV1 is the body of POST
// /v1/channels/{lobby}/temporary-rooms (decision D-B3-3): the caller makes a
// room from a lobby. Every field is optional and each is bounded by the
// lobby's template and the limits: a field left out takes the template's.
// The answer is the room's ChannelV0 in a CreateChannelResponseV1.
type CreateTemporaryRoomRequestV1 struct {
	Name     string              `json:"name,omitempty"`
	Access   TemporaryRoomAccess `json:"access,omitempty"`
	Capacity *int64              `json:"capacity,omitempty"`
}

// Validate reports whether each field present is well-formed. Whether the
// capacity is within the temporary_room_max_capacity limit, and whether the
// lobby allows the access, is the server's to decide.
func (r CreateTemporaryRoomRequestV1) Validate() error {
	if r.Name != "" {
		if err := validateTemporaryRoomName(r.Name); err != nil {
			return err
		}
	}
	if err := validateTemporaryRoomAccess(r.Access); err != nil {
		return err
	}
	return validateTemporaryRoomCapacity("capacity", r.Capacity)
}

// PutTemporaryRoomRequestV1 is the body of a room owner's write to their
// room (03 §6.5): the fields to change; one left out keeps its value. At
// least one must be present.
type PutTemporaryRoomRequestV1 struct {
	Name     *string              `json:"name,omitempty"`
	Capacity *int64               `json:"capacity,omitempty"`
	Access   *TemporaryRoomAccess `json:"access,omitempty"`
}

// Validate reports whether the request changes something and each field
// present is well-formed.
func (r PutTemporaryRoomRequestV1) Validate() error {
	if r.Name == nil && r.Capacity == nil && r.Access == nil {
		return errors.New("schema: the request changes no temporary room setting")
	}
	if r.Name != nil {
		if err := validateTemporaryRoomName(*r.Name); err != nil {
			return err
		}
	}
	if r.Access != nil && !r.Access.Valid() {
		return fmt.Errorf("schema: temporary room access must be one of: %s", strings.Join(Vocabularies["TemporaryRoomAccess"], ", "))
	}
	return validateTemporaryRoomCapacity("capacity", r.Capacity)
}

// PutTemporaryRoomOwnerRequestV1 is the body of the reassignment of a
// room (03 §6.5), by a manage_channels holder or a lobby manager: the
// participant who is to own it. Whether that person is eligible is the
// server's to decide.
type PutTemporaryRoomOwnerRequestV1 struct {
	PrincipalID int64 `json:"principal_id"`
}

// Validate reports whether PrincipalID names a principal.
func (r PutTemporaryRoomOwnerRequestV1) Validate() error {
	if r.PrincipalID <= 0 {
		return fmt.Errorf("schema: temporary room principal_id must be positive, got %d", r.PrincipalID)
	}
	return nil
}
