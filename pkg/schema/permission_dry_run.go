package schema

import "encoding/json"

// Dry runs of permission writes (Permissions V2 B7a, issue #3250;
// docs/design/permissions-v2/03-design.md §7 item 3 and §13 finding 8;
// decision D-B7-3). PUT /v1/permissions, PUT
// /v1/principals/{id}/invite-permission and PUT
// /v1/principals/{id}/voice-permission take ?dry_run=1 (or true): the route
// runs exactly as the real write does, inside the same write transaction,
// and then rolls the transaction back. The answer is what the write would
// produce, plus its consequences. A refusal answers exactly as the real write
// would.
//
// A dry run writes nothing: no audit row, no event, no notification, no
// voice action and no revision bump. Its consequences name only people the
// caller may see now (their directory view, ADR-013 decision 9) and count
// everyone else in Others; they carry no channel, DM or call data.
//
// Everything here is additive: new answers to a query parameter older
// servers refuse, so no published fixture changes and no version moves.

// PermissionPersonV1 is one person (or agent) a consequence names, whom the
// caller may see.
type PermissionPersonV1 struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// MaxPermissionConsequenceNamed bounds PermissionPeopleV1.Named: a server
// names at most this many people in one list, and counts the rest in Others,
// so a dry run's answer stays small however many people it touches.
const MaxPermissionConsequenceNamed = 100

// PermissionPeopleV1 is a set of principals a consequence touches: Count is
// every one of them; Named lists, in id order, those the caller may see now,
// at most MaxPermissionConsequenceNamed of them, and Others counts the rest,
// unseen or past the bound. Count is always Others plus the length of Named.
type PermissionPeopleV1 struct {
	Count  int                  `json:"count"`
	Named  []PermissionPersonV1 `json:"named"`
	Others int                  `json:"others"`
}

// PermissionLinksConsequenceV1 is the links a write would stop: Links is how
// many, and Makers the distinct people who made them.
type PermissionLinksConsequenceV1 struct {
	Links  int                `json:"links"`
	Makers PermissionPeopleV1 `json:"makers"`
}

// PermissionGrantsConsequenceV1 is the agent grants a write would suspend
// over their sponsor's ceiling (Permissions V2 B5): Grants is how many, and
// Agents the distinct agents that hold them.
type PermissionGrantsConsequenceV1 struct {
	Grants int                `json:"grants"`
	Agents PermissionPeopleV1 `json:"agents"`
}

// PermissionProfileChangeV1 is the member profile label a write would move:
// From is the label stored now and To the one after ("" for none stored).
type PermissionProfileChangeV1 struct {
	From MemberProfile `json:"from,omitempty"`
	To   MemberProfile `json:"to,omitempty"`
}

// PermissionLimitConsequenceV1 is one limit whose effective value a write
// would change: Old and New are the effective bounds, absent where there is
// no bound (PermissionLimitV1.Effective).
type PermissionLimitConsequenceV1 struct {
	Limit PermissionLimit `json:"limit"`
	Old   *int64          `json:"old,omitempty"`
	New   *int64          `json:"new,omitempty"`
}

// PermissionConsequencesV1 is what a permission write would change for
// whom, computed from the same in-transaction state the real write's effects
// use:
//
//   - MemberLinksSuspended: open member links and personal invites that
//     would stop working, because their maker loses make_member_links or (a
//     may_invite brake) because the write closes them;
//   - SignInLinksSuspended: live sign-in, reset and enrolment links whose
//     maker loses act_as_members;
//   - LoseVoice, LoseShare, LoseCamera: people who would lose use_voice,
//     share_screen or use_camera now;
//   - VoiceSessionsEnded, SharesEnded, CamerasEnded: of those, the people in
//     voice, sharing a screen or holding a camera now, whose live media
//     would end;
//   - DirectoryNarrowed: people who would lose see_member_directory;
//   - AgentGrantsSuspended: agent grants suspended over their sponsor's
//     ceiling;
//   - Profile: the member profile label, when it would change;
//   - Limits: each limit whose effective value would change, in
//     PermissionLimits order.
type PermissionConsequencesV1 struct {
	MemberLinksSuspended PermissionLinksConsequenceV1   `json:"member_links_suspended"`
	SignInLinksSuspended PermissionLinksConsequenceV1   `json:"sign_in_links_suspended"`
	LoseVoice            PermissionPeopleV1             `json:"lose_voice"`
	LoseShare            PermissionPeopleV1             `json:"lose_share"`
	LoseCamera           PermissionPeopleV1             `json:"lose_camera"`
	VoiceSessionsEnded   PermissionPeopleV1             `json:"voice_sessions_ended"`
	SharesEnded          PermissionPeopleV1             `json:"shares_ended"`
	CamerasEnded         PermissionPeopleV1             `json:"cameras_ended"`
	DirectoryNarrowed    PermissionPeopleV1             `json:"directory_narrowed"`
	AgentGrantsSuspended PermissionGrantsConsequenceV1  `json:"agent_grants_suspended"`
	Profile              *PermissionProfileChangeV1     `json:"profile,omitempty"`
	Limits               []PermissionLimitConsequenceV1 `json:"limits"`
}

// PermissionsDryRunResponseV1 is the answer to PUT /v1/permissions?dry_run=1
// that the real write would accept: DryRun is always true, Document is the
// document the write would produce (its revision included: send the real
// write with the revision you read, not this one), and Consequences what it
// would change for whom.
type PermissionsDryRunResponseV1 struct {
	DryRun       bool                     `json:"dry_run"`
	Document     PermissionsResponseV1    `json:"document"`
	Consequences PermissionConsequencesV1 `json:"consequences"`
}

// PrincipalBrakeDryRunResponseV1 is the answer to a dry run of PUT
// /v1/principals/{id}/invite-permission or .../voice-permission that the
// real write would accept: DryRun is always true; PrincipalID the person;
// exactly one of VoiceAllowed and MayInvite, the brake's value after the
// write; Changed whether the write would change it; and Consequences, which
// for a brake are that person's open links and live media.
type PrincipalBrakeDryRunResponseV1 struct {
	DryRun       bool                     `json:"dry_run"`
	PrincipalID  int64                    `json:"principal_id"`
	VoiceAllowed *bool                    `json:"voice_allowed,omitempty"`
	MayInvite    *bool                    `json:"may_invite,omitempty"`
	Changed      bool                     `json:"changed"`
	Consequences PermissionConsequencesV1 `json:"consequences"`
}

// MarshalJSON writes Named as [] when nil, never null.
func (p PermissionPeopleV1) MarshalJSON() ([]byte, error) {
	type wire PermissionPeopleV1
	w := wire(p)
	if w.Named == nil {
		w.Named = []PermissionPersonV1{}
	}
	return json.Marshal(w)
}

// MarshalJSON writes Limits as [] when nil, never null.
func (c PermissionConsequencesV1) MarshalJSON() ([]byte, error) {
	type wire PermissionConsequencesV1
	w := wire(c)
	if w.Limits == nil {
		w.Limits = []PermissionLimitConsequenceV1{}
	}
	return json.Marshal(w)
}
