package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Roles and permissions wire shapes (issue #1012, ADR-014,
// docs/design/admin-roles.md §8). The roles are fixed (owner, operator,
// member, and the per-channel manager); what each server role may do is a
// closed catalog of permissions, each with a member cell and an operator
// cell. Owners hold every permission and have no column. Agents hold no role
// and, by default, no permission: their rights are their manifest's
// capabilities and channel grants (ADR-000 D10), plus the agent-grantable
// permissions an owner lists in that manifest (AgentManifestV1.Permissions;
// ADR-014 as amended by #1326, docs/design/ai-administrators.md).
//
// Everything here is additive. The REST bodies carry no schema-name field
// and are versioned by their V1 suffix; the events document carries one
// (PermissionsChangedSchemaV1).

// Permission names one configurable right of a server role (ADR-014). The
// vocabulary is closed on the server, which refuses an unknown value, and
// client-tolerant: a client shows a value it does not know by its name and
// never sends one.
//
// The rule for adding a permission later: its default (Default) must
// reproduce what the server did before it existed, so that an upgrade
// changes nothing. An absent stored row reads as the default, so a new value
// needs no migration (design §4.1, §9). A new constant goes at the end of
// the catalog, in Permissions and in Vocabularies.
type Permission string

const (
	// PermCreatePublicChannels: create a public channel, and become its
	// manager. Members and operators: on by default.
	PermCreatePublicChannels Permission = "create_public_channels"
	// PermCreatePrivateChannels: create a private channel, and become its
	// manager. Members and operators: on by default.
	PermCreatePrivateChannels Permission = "create_private_channels"
	// PermMakeMemberLinks: make member links (and personal invites on v1
	// while that route answers). Members and operators: on by default. The
	// may_invite brake withholds it from members only.
	PermMakeMemberLinks Permission = "make_member_links"
	// PermSeeMemberDirectory: read the whole member directory. Members: on by
	// default. Operators: fixed on.
	PermSeeMemberDirectory Permission = "see_member_directory"
	// PermUseVoice: join voice in channels one is in. Members and operators:
	// on by default. The voice_allowed brake withholds it.
	PermUseVoice Permission = "use_voice"
	// PermShareScreen: share a screen in voice. Requires PermUseVoice in the
	// same column. Members and operators: on by default. The voice_allowed
	// brake withholds it.
	PermShareScreen Permission = "share_screen"
	// PermManageMembers: administer people and agents without speaking as
	// them (design §4.1 row 7). Operator-only; on by default.
	PermManageMembers Permission = "manage_members"
	// PermActAsMembers: sign in as, and post as, any person or agent who
	// isn't an owner: credentials, sign-in links and hooks for someone else.
	// Requires PermManageMembers in the same column. Operator-only; on by
	// default.
	PermActAsMembers Permission = "act_as_members"
	// PermManageChannels: administer every channel, and see and name
	// channels the holder is not in (design §4.1 row 9). Operator-only; on
	// by default.
	PermManageChannels Permission = "manage_channels"
	// PermChangeServerSettings: change server-wide policy, and the member
	// column of the permissions document. Operator-only; off by default.
	PermChangeServerSettings Permission = "change_server_settings"
	// PermReadAuditLog: export the audit trail, which names every member and
	// every private channel. Operator-only; off by default.
	PermReadAuditLog Permission = "read_audit_log"
	// PermUseCamera: turn on a camera in voice, in channels one is in
	// (ADR-015, docs/design/webcam-video.md §3.1). Requires PermUseVoice in
	// the same column. Members and operators: off by default, because before
	// it existed nobody could publish a camera and an upgrade changes nothing
	// (ADR-014 decision 2). Owners always hold it. The voice_allowed brake
	// withholds it; there is no camera-only brake.
	PermUseCamera Permission = "use_camera"
	// PermCreateTemporaryRooms: start a temporary voice room from a lobby
	// (Permissions V2 B3, issue #3230; docs/design/permissions-v2/03-design.md
	// §6.1; ADR-014's 2026-12-15 amendment, item A3). Requires PermUseVoice
	// in the same column, so the voice_allowed brake withholds it as it
	// withholds share_screen. Members: off by default, because before it
	// existed nobody could start a room and an upgrade changes nothing
	// (ADR-014 decision 2). Operators: on by default. Nothing is fixed. Not
	// agent-grantable. It is independent of channel creation: it never grants
	// create_public_channels or create_private_channels, and they never grant
	// it. The Community and Workplace member profiles turn it on, when one is
	// chosen by name (ADR-014 amendment B6-B).
	PermCreateTemporaryRooms Permission = "create_temporary_rooms"
)

// Permissions is the catalog in wire order: the order of every list of
// permissions on the wire and in every view.
var Permissions = []Permission{
	PermCreatePublicChannels,
	PermCreatePrivateChannels,
	PermMakeMemberLinks,
	PermSeeMemberDirectory,
	PermUseVoice,
	PermShareScreen,
	PermManageMembers,
	PermActAsMembers,
	PermManageChannels,
	PermChangeServerSettings,
	PermReadAuditLog,
	PermUseCamera,
	PermCreateTemporaryRooms,
}

// Valid reports whether p is a permission of the catalog.
func (p Permission) Valid() bool {
	switch p {
	case PermCreatePublicChannels, PermCreatePrivateChannels, PermMakeMemberLinks, PermSeeMemberDirectory,
		PermUseVoice, PermShareScreen, PermManageMembers, PermActAsMembers, PermManageChannels,
		PermChangeServerSettings, PermReadAuditLog, PermUseCamera, PermCreateTemporaryRooms:
		return true
	default:
		return false
	}
}

// OperatorOnly reports whether p can never be granted to members: rows 7 to
// 11 of the catalog (manage_members, act_as_members, manage_channels,
// change_server_settings, read_audit_log). Rows 1 to 6, row 12 (use_camera)
// and row 13 (create_temporary_rooms) are member-grantable. An unknown permission is operator-only,
// so it can never reach a member: the fall-through fails closed and stays.
func (p Permission) OperatorOnly() bool {
	switch p {
	case PermCreatePublicChannels, PermCreatePrivateChannels, PermMakeMemberLinks, PermSeeMemberDirectory,
		PermUseVoice, PermShareScreen, PermUseCamera, PermCreateTemporaryRooms:
		return false
	default:
		return true
	}
}

// AgentGrantable reports whether p may be listed in an agent manifest's
// Permissions (issue #1326, docs/design/ai-administrators.md §3.1): the
// five operator permissions that administer things without speaking as
// anyone (manage_members, manage_channels, make_member_links,
// change_server_settings, read_audit_log). Never act_as_members, which is
// the one power the design rules out, and never a member permission: an
// agent has no voice and no camera, does not browse the directory as a
// member, and creates channels through manage_channels. Nor
// create_temporary_rooms, a member permission that needs voice. An unknown
// permission is not grantable, so the fall-through fails closed and stays.
func (p Permission) AgentGrantable() bool {
	switch p {
	case PermManageMembers, PermManageChannels, PermMakeMemberLinks,
		PermChangeServerSettings, PermReadAuditLog:
		return true
	default:
		return false
	}
}

// Fixed reports whether role r's cell for p is fixed, and if so its value
// (design §4.1). The member cell of every operator-only permission is fixed
// off, and the operator cell of see_member_directory is fixed on. Every
// other cell of the catalog is configurable, and Fixed answers (false,
// false) for it.
//
// The store applies fixed cells in code and never reads them from a row, so
// a stored row that contradicts one is ignored; nothing writes one (design
// §7.1, §9). An unknown permission or role is answered as fixed off, so it
// can never be granted.
func (p Permission) Fixed(r PermissionRole) (fixed, value bool) {
	if !p.Valid() || !r.Valid() {
		return true, false
	}
	switch {
	case r == PermissionRoleMember && p.OperatorOnly():
		return true, false
	case r == PermissionRoleOperator && p == PermSeeMemberDirectory:
		return true, true
	default:
		return false, false
	}
}

// Default reports p's default for role r: the value a cell has while no row
// is stored for it (design §4.1). Members hold rows 1 to 6 (channel
// creation, member links, the directory, voice and screen share) and row 12
// (use_camera); operators hold rows 1 to 9, row 12 and row 13
// (create_temporary_rooms); change_server_settings and read_audit_log are
// off for both. create_temporary_rooms is off for members: before it
// existed no one could start a temporary room (ADR-014 decision 2), and only
// choosing the Community or Workplace profile by name turns it on. Rows 1
// to 11 reproduce what a server did before the permission existed (ADR-014
// decision 2). use_camera is on by Nick's decision of 2026-11-05 (issue
// #1361, amending ADR-015 decisions 2 and 5); a server that existed before
// that keeps camera off, because migration 44 stored its cells as off. An
// unknown permission or role defaults to off.
//
// The permissions that are on by default for both roles are named, and the
// switch falls through to off: a permission added to the catalog without a
// case here is off until someone decides otherwise, never on (ADR-015,
// design §10).
func (p Permission) Default(r PermissionRole) bool {
	if !p.Valid() || !r.Valid() {
		return false
	}
	switch p {
	case PermCreatePublicChannels, PermCreatePrivateChannels, PermMakeMemberLinks,
		PermSeeMemberDirectory, PermUseVoice, PermShareScreen, PermUseCamera:
		return true
	case PermManageMembers, PermActAsMembers, PermManageChannels, PermCreateTemporaryRooms:
		return r == PermissionRoleOperator
	default:
		return false
	}
}

// Requires lists the permissions p depends on in the same column (design
// §4.4.2): share_screen, use_camera and create_temporary_rooms need
// use_voice, and act_as_members
// needs manage_members. A cell may be on only while every cell it requires
// in its column is on; the store checks this on every write and ANDs it into
// every answer. Nil for a permission with no dependency. The slice is the
// caller's.
func (p Permission) Requires() []Permission {
	switch p {
	case PermShareScreen, PermUseCamera, PermCreateTemporaryRooms:
		return []Permission{PermUseVoice}
	case PermActAsMembers:
		return []Permission{PermManageMembers}
	default:
		return nil
	}
}

// PermissionRole names a column of the permissions document. Closed and
// client-tolerant. Owners have no column: they hold every permission. A
// later "guest" column is an addition (design §3.4). It is not
// PrincipalRole: the wire keeps a principal's role as operator or member
// plus the owner mark (ADR-010).
type PermissionRole string

const (
	PermissionRoleMember   PermissionRole = "member"
	PermissionRoleOperator PermissionRole = "operator"
)

// Valid reports whether r is a column of the permissions document.
func (r PermissionRole) Valid() bool {
	switch r {
	case PermissionRoleMember, PermissionRoleOperator:
		return true
	default:
		return false
	}
}

// PermissionPreset names a value of the member column (design §6). Applying
// one chooses the nearest member profile (Profile, ADR-014 amendment
// D-B6-2): it sets that profile's member cells and limits, once, and leaves
// a cell chosen by name only (Permission.ChosenByNameOnly) as it stands.
// The profile's table, in the server's store, is the only list of what a
// preset sets. Closed and client-tolerant.
type PermissionPreset string

const (
	// PresetPersonal: a personal server. Members keep voice, screen share and
	// their camera and nothing else: no channel creation, no member links, no
	// directory.
	PresetPersonal PermissionPreset = "personal"
	// PresetGroup: a group server. Members see the directory, create public
	// channels and make member links; not private channels.
	PresetGroup PermissionPreset = "group"
)

// Valid reports whether p is a known preset.
func (p PermissionPreset) Valid() bool {
	switch p {
	case PresetPersonal, PresetGroup:
		return true
	default:
		return false
	}
}

// PermissionsWarning is a condition of the permissions document the owner
// should know about, never a refusal (design §6, O11). It also appears on
// the channel-settings answer (ChannelSettingsResponseV1.Warnings, ADR-013
// issue #978): marking a channel default while members do not hold
// see_member_directory raises PermissionsWarningDefaultChannelExposesMembers
// there, at the moment the condition is made. Closed and client-tolerant.
type PermissionsWarning string

const (
	// PermissionsWarningDefaultChannelExposesMembers: the member directory is
	// off for members and at least one default channel exists, whose members
	// all see each other.
	PermissionsWarningDefaultChannelExposesMembers PermissionsWarning = "default_channel_exposes_members"
	// PermissionsWarningOpenSignupOn: member links are off for members, but
	// open sign-up still lets anyone in through the address.
	PermissionsWarningOpenSignupOn PermissionsWarning = "open_signup_on"
	// PermissionsWarningMemberLinksWhileInviteOnly: open sign-up is off, but
	// the member cell of make_member_links is on, so members can still bring
	// people in (Permissions V2 B1, docs/design/permissions-v2/03-design.md
	// §4.3): the missing direction of open_signup_on. An addition to the
	// closed, client-tolerant vocabulary; it refuses nothing.
	PermissionsWarningMemberLinksWhileInviteOnly PermissionsWarning = "member_links_while_invite_only"
)

// Valid reports whether w is a known warning.
func (w PermissionsWarning) Valid() bool {
	switch w {
	case PermissionsWarningDefaultChannelExposesMembers, PermissionsWarningOpenSignupOn,
		PermissionsWarningMemberLinksWhileInviteOnly:
		return true
	default:
		return false
	}
}

// IssuedKind says what an IssuedByOperatorV1 is. Closed and client-tolerant.
type IssuedKind string

const (
	// IssuedCredential: a credential; its id is what the credential revoke
	// route takes.
	IssuedCredential IssuedKind = "credential"
	// IssuedHook: a hook; its id is what the hook revoke route takes.
	IssuedHook IssuedKind = "hook"
)

// Valid reports whether k is a known kind.
func (k IssuedKind) Valid() bool {
	switch k {
	case IssuedCredential, IssuedHook:
		return true
	default:
		return false
	}
}

// Error codes of the permission checks (ErrorV0.Code; design §7.4, §8.2).
// Existing codes stay wherever they already answer the same question
// (forbidden for a member on an operator route, voice_not_allowed,
// invite_not_allowed), and each then also carries Error.Permission.
const (
	// ErrorCodePermissionDenied (HTTP 403): the caller lacks the permission
	// named in Error.Permission, and no older code already says so.
	ErrorCodePermissionDenied = "permission_denied"
	// ErrorCodePermissionsStale (HTTP 409): a PUT /v1/permissions carried a
	// revision that is not the current one. The client re-reads GET
	// /v1/permissions before deciding again.
	ErrorCodePermissionsStale = "permissions_stale"
	// ErrorCodePermissionsConflict (HTTP 409): the change would break
	// precedence (members never exceed operators) or a dependency
	// (Permission.Requires); the message names the permission.
	ErrorCodePermissionsConflict = "permissions_conflict"
	// ErrorCodeSetupAlreadyChosen (HTTP 409): a PUT /v1/permissions/setup
	// reached a server whose setup choice is no longer pending: it was made
	// before, by this caller or another owner, or the server was frozen as
	// existing (Permissions V2 B1, design §4.1). Nothing was written.
	ErrorCodeSetupAlreadyChosen = "setup_already_chosen"
)

// Audit actions of the setup choice and the freeze (Permissions V2 B1,
// docs/design/permissions-v2/03-design.md §4.1 and §4.2). Subject is always
// "server". permissions_changed and permissions_initialized are the store's
// (internal/server/store/permissions.go).
const (
	// AuditActionSetupChosen records an owner's setup choice: actor the
	// owner; detail the choice, the member cells it turned off and any it
	// clamped to the operator column. Written by PUT /v1/permissions/setup
	// and the bootstrap flag, never by a migration.
	AuditActionSetupChosen = "setup_chosen"
	// AuditActionPermissionsFrozen is written once, by the B1 migration, on
	// a database with history: actor "system"; detail every configurable
	// cell it stored, as <role>.<permission>=<value>. No cell's value
	// changes, so the revision stays and no permissions_changed is sent.
	AuditActionPermissionsFrozen = "permissions_frozen"
)

// SetupChoice is how a server's permissions began (Permissions V2 B1,
// docs/design/permissions-v2/03-design.md §4.1, §4.2): one stored row,
// which no authorization check reads. The cells stay authoritative, and
// changing a cell later does not change the recorded choice. It exists so a
// client knows whether to ask the owner, and so the audit trail says how a
// server began. Closed and client-tolerant: a client shows a value it does
// not know by its name, and asks the owner only on pending.
//
// "Setup choice" is the name; "server mode" already means CONCHD_MODE
// (ADR-011, ServerMode).
type SetupChoice string

const (
	// SetupChoicePending: a new server whose owner has not answered. It runs
	// the defaults, which let members create private channels. Choosing Open
	// selects Community, which turns off private channel creation for members.
	SetupChoicePending SetupChoice = "pending"
	// SetupChoiceOpen: the owner chose open, which selects the Community
	// profile: members create public channels, make member links and see
	// the member directory.
	SetupChoiceOpen SetupChoice = "open"
	// SetupChoiceRestricted: the owner chose restricted, the personal
	// preset: members keep voice, screen share and camera, and nothing else.
	// It hides the member directory from members.
	SetupChoiceRestricted SetupChoice = "restricted"
	// SetupChoiceExisting: a server that existed before the setup choice,
	// frozen by the B1 migration with every cell stored as it read then.
	SetupChoiceExisting SetupChoice = "existing"
)

// Valid reports whether c is a known setup choice.
func (c SetupChoice) Valid() bool {
	switch c {
	case SetupChoicePending, SetupChoiceOpen, SetupChoiceRestricted, SetupChoiceExisting:
		return true
	default:
		return false
	}
}

// Choosable reports whether an owner may choose c: open or restricted. A
// server is pending until it is chosen, and only a migration records
// existing.
func (c SetupChoice) Choosable() bool {
	return c == SetupChoiceOpen || c == SetupChoiceRestricted
}

// PermissionsSetupRequestV1 is the body of PUT /v1/permissions/setup
// (Permissions V2 B1, design §4.1): an owner's one-time setup choice. Choice
// is open or restricted. Revision is the permissions revision the caller
// read; a stale one is 409 permissions_stale, as for PUT /v1/permissions.
// The answer is PermissionsResponseV1.
type PermissionsSetupRequestV1 struct {
	Choice   SetupChoice `json:"choice"`
	Revision int64       `json:"revision"`
}

// Validate reports whether the request is well-formed on its own: choice
// open or restricted, revision positive. Whether the caller is an owner and
// the choice still pending are the server's to check, inside its write.
func (r PermissionsSetupRequestV1) Validate() error {
	if !r.Choice.Choosable() {
		return fmt.Errorf("schema: choice must be one of: %s, %s", SetupChoiceOpen, SetupChoiceRestricted)
	}
	if r.Revision <= 0 {
		return errors.New("schema: revision must be positive")
	}
	return nil
}

// MaxPermissionChanges is the most cells one PUT /v1/permissions may set.
const MaxPermissionChanges = 32

// PermissionRowV1 is one permission's cells in the permissions document.
// Fixed cells are reported (MemberFixed, OperatorFixed; omitted when false)
// so a client draws them locked without knowing the rules; a fixed cell's
// Member or Operator is its fixed value.
type PermissionRowV1 struct {
	Permission    Permission `json:"permission"`
	Member        bool       `json:"member"`
	Operator      bool       `json:"operator"`
	MemberFixed   bool       `json:"member_fixed,omitempty"`
	OperatorFixed bool       `json:"operator_fixed,omitempty"`
}

// PermissionPresetV1 is one preset as the server defines it. Member is what
// members would hold once it was applied to the document it comes with, in
// catalog order: every member permission the preset turns on, and a cell it
// leaves as it stands (Permission.ChosenByNameOnly) when that cell is on. So
// the difference between Member and the rows' member column is exactly what
// applying the preset changes there. Member is never null. The limits it
// sets are its profile's (PermissionsResponseV1.Profiles).
type PermissionPresetV1 struct {
	Preset PermissionPreset `json:"preset"`
	Member []Permission     `json:"member"`
}

// MarshalJSON writes Member as [] when nil, never null.
func (p PermissionPresetV1) MarshalJSON() ([]byte, error) {
	type wire PermissionPresetV1
	w := wire(p)
	if w.Member == nil {
		w.Member = []Permission{}
	}
	return json.Marshal(w)
}

// PermissionsResponseV1 is the body of GET /v1/permissions (any operator)
// and the answer to PUT /v1/permissions.
//
//   - Revision increases by one on every change that changes a cell, a
//     limit or the stored member profile; a server that has never changed
//     one answers 1.
//   - Rows lists every permission once, in catalog order.
//   - Preset is the preset the member column equals, omitted when it equals
//     none. A cell a preset leaves as it stands, and the limits, are not
//     compared.
//   - Presets is every preset as the server defines it.
//   - Editable lists the columns the caller may change: both for an owner,
//     ["member"] for an operator holding change_server_settings, []
//     otherwise.
//   - Warnings are conditions to show, never refusals.
//   - UpdatedAt is when a cell or a limit last changed.
//   - SetupChoice is how the server's permissions began (Permissions V2
//     B1): pending until the owner answers, so a client knows whether to
//     ask. It decides nothing. Omitted by a server from before B1.
//   - Limits is the limits block (Permissions V2 B6, permission_limits.go):
//     every limit once, in PermissionLimits order, with what an owner
//     stored, the default, the ceiling and the effective bound. Omitted by
//     a server from before B6.
//   - Profile is the stored member profile (Permissions V2 B6,
//     member_profile.go): private, community, workplace or custom. It
//     decides no authorization. Omitted by a server from before B6, and by
//     one that has stored none yet (a new server whose owner has not made
//     the setup choice).
//   - Profiles is every profile an owner may choose, as the server defines
//     it. Omitted by a server from before B6.
//
// Rows, Presets, Editable and Warnings are never null.
type PermissionsResponseV1 struct {
	Revision  int64                `json:"revision"`
	Rows      []PermissionRowV1    `json:"rows"`
	Preset    PermissionPreset     `json:"preset,omitempty"`
	Presets   []PermissionPresetV1 `json:"presets"`
	Editable  []PermissionRole     `json:"editable"`
	Warnings  []PermissionsWarning `json:"warnings"`
	UpdatedAt Timestamp            `json:"updated_at"`
	// IssuedToOthers is filled only in the answer to a PUT that turned
	// act_as_members off for operators: the live credentials and hooks that
	// operators issued to principals other than themselves, from the audit
	// trail (design §7.5, O13), so the owner can revoke them. Taking the
	// permission away does not end them. Omitted otherwise, and when there
	// are none.
	IssuedToOthers []IssuedByOperatorV1 `json:"issued_to_others,omitempty"`
	// SetupChoice is the stored setup choice (SetupChoice). Optional: a
	// server from before Permissions V2 B1 omits it.
	SetupChoice SetupChoice `json:"setup_choice,omitempty"`
	// Limits is the limits block (PermissionLimitV1). Optional: a server
	// from before Permissions V2 B6 omits it.
	Limits []PermissionLimitV1 `json:"limits,omitempty"`
	// Profile is the stored member profile (MemberProfile). Optional: a
	// server from before Permissions V2 B6 omits it, and so does one that
	// has stored none.
	Profile MemberProfile `json:"profile,omitempty"`
	// Profiles is every choosable profile (MemberProfileV1), in
	// MemberProfiles order. Optional: a server from before B6 omits it.
	Profiles []MemberProfileV1 `json:"profiles,omitempty"`
}

// MarshalJSON writes Rows, Presets, Editable and Warnings as [] when nil,
// never null.
func (r PermissionsResponseV1) MarshalJSON() ([]byte, error) {
	type wire PermissionsResponseV1
	w := wire(r)
	if w.Rows == nil {
		w.Rows = []PermissionRowV1{}
	}
	if w.Presets == nil {
		w.Presets = []PermissionPresetV1{}
	}
	if w.Editable == nil {
		w.Editable = []PermissionRole{}
	}
	if w.Warnings == nil {
		w.Warnings = []PermissionsWarning{}
	}
	return json.Marshal(w)
}

// IssuedByOperatorV1 is one live credential or hook an operator issued to
// someone other than themself. ID is what the revoke route of its Kind
// takes; PrincipalID is whom it speaks as, and IssuedBy the operator that
// issued it, or stands behind it. An item held by an owner is never
// listed, whoever issued it (an owner who has since been demoted, say),
// and never revoked by POST /v1/principals/{id}/issued/revoke-all: owners'
// credentials and hooks end deliberately, one by one or through their own
// revoke-all, never as a side effect of cleaning up after someone else.
// Nor is an item an owner issued listed: owners keep act_as_members.
type IssuedByOperatorV1 struct {
	Kind        IssuedKind `json:"kind"`
	ID          int64      `json:"id"`
	PrincipalID int64      `json:"principal_id"`
	IssuedBy    int64      `json:"issued_by"`
	IssuedAt    Timestamp  `json:"issued_at"`
}

// PermissionChangeV1 sets one cell: role's cell for permission, on or off.
type PermissionChangeV1 struct {
	Permission Permission     `json:"permission"`
	Role       PermissionRole `json:"role"`
	Granted    bool           `json:"granted"`
}

// PutPermissionsRequestV1 is the body of PUT /v1/permissions: an owner, or
// an operator holding change_server_settings for member cells only; recent
// authentication always.
//
// It is a patch. Changes sets the cells it names and leaves every other
// cell, so a client that does not know a later permission never clears it.
// Preset sets the member column to that preset (PermissionPresetV1),
// expanded by the server into cell changes and checked as they would be.
// Limits sets or clears the limits it names (PermissionLimitChangeV1,
// Permissions V2 B6) and leaves every other limit. Profile chooses a member
// profile (MemberProfile, Permissions V2 B6): the server writes every member
// cell and limit the profile names, checked as those changes sent by hand,
// and stores the label; custom cannot be chosen. A preset now chooses the
// nearest profile (PermissionPreset.Profile, ADR-014 amendment D-B6-2).
// Exactly one of Changes, Preset, Limits and Profile is set. Revision is the
// revision the caller read; a stale one is 409 permissions_stale.
//
// ProfileValues, optional and only with Profile, is the profile's expansion
// as the writer saw it (the admin door stores it with the request, so a
// decider sees what is applied): when it no longer equals the server's
// table, the write is 409 permissions_stale and nothing is written.
type PutPermissionsRequestV1 struct {
	Revision int64                `json:"revision"`
	Changes  []PermissionChangeV1 `json:"changes,omitempty"`
	Preset   PermissionPreset     `json:"preset,omitempty"`
	// Limits is optional: a client from before B6 never sends it.
	Limits []PermissionLimitChangeV1 `json:"limits,omitempty"`
	// Profile is optional: a client from before B6 never sends it.
	Profile MemberProfile `json:"profile,omitempty"`
	// ProfileValues is optional, and only with Profile.
	ProfileValues *MemberProfileV1 `json:"profile_values,omitempty"`
}

// Validate reports whether the request is well-formed on its own: revision
// positive; exactly one of changes, preset, limits and profile; limits as
// validateLimitChanges says; a profile that may be chosen (never custom),
// with profile_values, when given, for the same profile; changes with 1 to
// MaxPermissionChanges entries, no (permission, role) pair twice; every
// value known; no member grant of an operator-only permission; no change to
// a fixed cell. Precedence, the dependencies and what the caller may write
// need the stored column and the caller, so they are the store's to check
// (design §4.4).
func (r PutPermissionsRequestV1) Validate() error {
	if r.Revision <= 0 {
		return errors.New("schema: revision must be positive")
	}
	set := 0
	for _, has := range []bool{r.Changes != nil, r.Preset != "", r.Limits != nil, r.Profile != ""} {
		if has {
			set++
		}
	}
	if set != 1 {
		return errNoPermissionsChange
	}
	if r.ProfileValues != nil && r.Profile == "" {
		return errors.New("schema: profile_values is given only with profile")
	}
	if r.Profile != "" {
		if !r.Profile.Choosable() {
			return fmt.Errorf("schema: profile must be one of: %s", strings.Join(values(MemberProfiles...), ", "))
		}
		if r.ProfileValues != nil {
			if r.ProfileValues.Profile != r.Profile {
				return errors.New("schema: profile_values.profile must be the profile chosen")
			}
			return r.ProfileValues.validate()
		}
		return nil
	}
	if r.Limits != nil {
		return validateLimitChanges(r.Limits)
	}
	if r.Preset != "" {
		if !r.Preset.Valid() {
			return fmt.Errorf("schema: preset must be one of: %s", strings.Join(Vocabularies["PermissionPreset"], ", "))
		}
		return nil
	}
	if len(r.Changes) == 0 || len(r.Changes) > MaxPermissionChanges {
		return fmt.Errorf("schema: changes must have 1 to %d entries", MaxPermissionChanges)
	}
	type cell struct {
		p Permission
		r PermissionRole
	}
	seen := make(map[cell]bool, len(r.Changes))
	for i, c := range r.Changes {
		if !c.Permission.Valid() {
			return fmt.Errorf("schema: changes[%d].permission must be one of: %s", i, strings.Join(Vocabularies["Permission"], ", "))
		}
		if !c.Role.Valid() {
			return fmt.Errorf("schema: changes[%d].role must be one of: %s", i, strings.Join(Vocabularies["PermissionRole"], ", "))
		}
		k := cell{c.Permission, c.Role}
		if seen[k] {
			return fmt.Errorf("schema: changes[%d] sets %s for %s a second time", i, c.Permission, c.Role)
		}
		seen[k] = true
		if c.Role == PermissionRoleMember && c.Granted && c.Permission.OperatorOnly() {
			return fmt.Errorf("schema: changes[%d]: %s is operator-only and cannot be granted to members", i, c.Permission)
		}
		if fixed, _ := c.Permission.Fixed(c.Role); fixed {
			return fmt.Errorf("schema: changes[%d]: the %s cell of %s is fixed and cannot be changed", i, c.Role, c.Permission)
		}
	}
	return nil
}

// PermissionsChangedSchemaV1 is the events-socket document that says the
// receiver's effective permissions may have changed (design §8.6). It
// carries nothing else: the client re-reads GET /v1/whoami and, if it shows
// the matrix, GET /v1/permissions. Content-free, as
// conch.directory_changed.v1 is. It is sent to every human principal's
// sockets after a change to the document, and to the target alone after a
// change to one of their brakes.
const PermissionsChangedSchemaV1 = "conch.permissions_changed.v1"

// PermissionsChangedV1 is the conch.permissions_changed.v1 document.
type PermissionsChangedV1 struct {
	// Schema is the frame discriminator; always PermissionsChangedSchemaV1.
	Schema string `json:"schema"`
}

// Validate reports whether the document names its schema.
func (d PermissionsChangedV1) Validate() error {
	if d.Schema != PermissionsChangedSchemaV1 {
		return fmt.Errorf("schema: permissions changed schema must be %q, got %q", PermissionsChangedSchemaV1, d.Schema)
	}
	return nil
}
