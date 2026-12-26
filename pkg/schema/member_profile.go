package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Member profiles (Permissions V2 B6, issue #3159;
// docs/design/permissions-v2/03-design.md §4.4; ADR-014 amendment B6-A to
// B6-C). A member profile is a stored label on the permissions document,
// plus the member cells and limits that choosing it last wrote. It is called
// a "member profile", never a "server mode": ADR-011 uses "server mode" for
// CONCHD_MODE.
//
// The label decides no authorization: the cells stay authoritative for every
// check. One server behaviour is keyed on it, the Private operator-join
// confirmation (issue #3160), which can only add a step. Profiles replace
// the presets for new choices (D-B6-2): a PUT /v1/permissions that names a
// preset chooses the nearest profile (PermissionPreset.Profile).
//
// Everything here is additive: a client from before B6 ignores the fields,
// and no published fixture changes.

// MemberProfile names a member profile, or custom. Closed on the server and
// client-tolerant: a client shows a value it does not know by its name. A
// later profile goes at the end, in Vocabularies.
type MemberProfile string

const (
	// ProfilePrivate: friends and family. Members keep voice, screen share
	// and camera, and nothing else: no directory, no channel creation, no
	// member links; a lifetime cap of 0 channels per member. An operator
	// joining a private channel confirms first (#3160).
	ProfilePrivate MemberProfile = "private"
	// ProfileCommunity: clubs and gaming. Members see the directory, create
	// public channels (capped at 10 over their lifetime) and make member
	// links; not private channels.
	ProfileCommunity MemberProfile = "community"
	// ProfileWorkplace: teams. Members see the directory and create public
	// and private channels (25 over their lifetime); admins invite, so no
	// member links.
	ProfileWorkplace MemberProfile = "workplace"
	// ProfileCustom: a server whose member cells or limits were edited
	// after a profile was stored, or that equalled no profile when it was
	// upgraded. Never chosen: only the server stores it.
	ProfileCustom MemberProfile = "custom"
)

// MemberProfiles is every profile an owner may choose, in the order the
// answer lists them (PermissionsResponseV1.Profiles).
var MemberProfiles = []MemberProfile{ProfilePrivate, ProfileCommunity, ProfileWorkplace}

// Valid reports whether p is a known value, custom included.
func (p MemberProfile) Valid() bool {
	switch p {
	case ProfilePrivate, ProfileCommunity, ProfileWorkplace, ProfileCustom:
		return true
	default:
		return false
	}
}

// Choosable reports whether a writer may choose p: any profile but custom,
// which only the server stores.
func (p MemberProfile) Choosable() bool {
	return p == ProfilePrivate || p == ProfileCommunity || p == ProfileWorkplace
}

// Profile is the profile a request naming preset p chooses (ADR-014
// amendment D-B6-2): group becomes community, personal becomes private. ""
// for an unknown preset.
func (p PermissionPreset) Profile() MemberProfile {
	switch p {
	case PresetGroup:
		return ProfileCommunity
	case PresetPersonal:
		return ProfilePrivate
	default:
		return ""
	}
}

// ChosenByNameOnly reports whether p is a member cell a profile writes only
// when an owner chooses the profile by name (Permissions V2 B3, issue #3230;
// ADR-014 amendment B6-B; D-B3-7): a cell that joined the catalog after B6,
// today create_temporary_rooms alone. A request naming a preset, which
// chooses the nearest profile, and the setup choice (open, restricted) leave
// such a cell as it stands, so a client previewing either leaves it too.
// The answer's profiles (PermissionsResponseV1.Profiles) still list it where
// the profile turns it on.
func (p Permission) ChosenByNameOnly() bool {
	return p == PermCreateTemporaryRooms
}

// AuditActionProfileChosen records a stored member profile: a PUT
// /v1/permissions that chose one (directly, or by naming a preset), and a
// setup choice, which stores its profile. Actor the writer; subject
// "server"; detail profile=<p>;source=<request|preset:<name>|setup:<choice>>;
// set_by=<actor>;set_at=<unix ms>. The cells and limits the choice changed
// are in the permissions_changed row of the same write. The upgrade's label
// writes no row.
const AuditActionProfileChosen = "profile_chosen"

// MemberProfileV1 is one profile as the server defines it: the member cells
// it turns on, in catalog order (every other member-grantable cell it turns
// off), and the limits it sets, each with a value, in PermissionLimits
// order. It names no operator cell: a profile leaves the operator column as
// it is. Member and Limits are never null.
//
// The answer sends every profile (PermissionsResponseV1.Profiles), so no
// client keeps a copy of the table. In a PUT it is
// PutPermissionsRequestV1.ProfileValues: the expansion the writer saw.
type MemberProfileV1 struct {
	Profile MemberProfile             `json:"profile"`
	Member  []Permission              `json:"member"`
	Limits  []PermissionLimitChangeV1 `json:"limits"`
}

// MarshalJSON writes Member and Limits as [] when nil, never null.
func (v MemberProfileV1) MarshalJSON() ([]byte, error) {
	type wire MemberProfileV1
	w := wire(v)
	if w.Member == nil {
		w.Member = []Permission{}
	}
	if w.Limits == nil {
		w.Limits = []PermissionLimitChangeV1{}
	}
	return json.Marshal(w)
}

// validate checks a profile expansion on its own: a choosable profile,
// known member-grantable permissions named once, and limits as a PUT's,
// each with a value.
func (v MemberProfileV1) validate() error {
	if !v.Profile.Choosable() {
		return fmt.Errorf("schema: profile_values.profile must be one of: %s", strings.Join(values(MemberProfiles...), ", "))
	}
	seen := make(map[Permission]bool, len(v.Member))
	for i, p := range v.Member {
		if !p.Valid() || p.OperatorOnly() {
			return fmt.Errorf("schema: profile_values.member[%d] must be a member permission", i)
		}
		if seen[p] {
			return fmt.Errorf("schema: profile_values.member[%d] names %s a second time", i, p)
		}
		seen[p] = true
	}
	if len(v.Limits) == 0 {
		return nil
	}
	if err := validateLimitChanges(v.Limits); err != nil {
		return errors.New(strings.Replace(err.Error(), "schema: limits", "schema: profile_values.limits", 1))
	}
	for i, l := range v.Limits {
		if l.Value == nil {
			return fmt.Errorf("schema: profile_values.limits[%d] must give a value", i)
		}
	}
	return nil
}
