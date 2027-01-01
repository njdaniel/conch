package schema

import (
	"errors"
	"fmt"
	"strings"
)

// Channel membership wire shapes (issue #90, ADR-003). A member is a
// principal on a channel's explicit member list. These shapes are additive and
// carry no schema-name field: they are REST bodies, versioned by the V1 type
// suffix. ChannelMembersV1 is the exception: it travels on the events socket,
// where every frame says what it is.

// ChannelMembershipVia is how a channel membership was made: its provenance
// (Permissions V2 B5, issue #3146; docs/design/permissions-v2/03-design.md
// §5.3 item 5 and 04-multi-community.md §2.3, §7.1). It is recorded when the
// member is added and does not change while the membership lasts; a member
// who is removed and added again gets the value of the new add.
//
// It exists for the grant ceiling: an agent's sponsor may delegate a channel
// grant only for a channel the sponsor is a member of by an ordinary path,
// which is one the channel's own rules admitted: an invite landing, a public
// self-join, the creator's row, or an add by someone who was then a manager
// of the channel (ADR-010 amendment of 2026-12-19, item 3). invite, self_join
// and added are those paths. operator_standing and break_glass are not, and a
// membership made by either never counts toward an agent's grant ceiling
// (Ordinary).
//
// The vocabulary is closed and client-tolerant: the server writes and accepts
// exactly these values, and a client shows one it does not know by its name
// rather than refusing the member list.
type ChannelMembershipVia string

const (
	// ChannelMembershipViaInvite: the member landed in the channel by
	// redeeming an invite: the channel was a landing channel of the member
	// link, or of the guest admission, that brought them in.
	ChannelMembershipViaInvite ChannelMembershipVia = "invite"
	// ChannelMembershipViaSelfJoin: the member joined a public channel
	// themselves (POST /v1/channels/{channel}/join).
	ChannelMembershipViaSelfJoin ChannelMembershipVia = "self_join"
	// ChannelMembershipViaAdded: the channel's own rules admitted the add:
	// someone who was then a manager of the channel added the member, or the
	// member made the channel and is in it as its creator.
	ChannelMembershipViaAdded ChannelMembershipVia = "added"
	// ChannelMembershipViaOperatorStanding: the add was admitted only by
	// manage_channels standing: whoever made it did not manage the channel
	// then. It is the value whether they added themselves or someone else,
	// and of every add through the AI-admin door (ADR-010 amendment, item
	// 3). An add made with a credential someone else issued is judged as the
	// issuer's as well. The membership is one like any other, except that it
	// never counts toward the ceiling of an agent the member sponsors, so
	// standing cannot be turned into an agent's grant: not the member's own
	// standing, and not that of whoever added them.
	ChannelMembershipViaOperatorStanding ChannelMembershipVia = "operator_standing"
	// ChannelMembershipViaBreakGlass: the membership was made by the
	// instance layer's break-glass principal (04-multi-community.md §3.2).
	// It is in the vocabulary from its first version so that the multi-
	// community phases add no value to a field clients already read. A
	// single-community server never writes it, and it never counts toward a
	// grant ceiling.
	ChannelMembershipViaBreakGlass ChannelMembershipVia = "break_glass"
)

// Valid reports whether v is a recognized provenance.
func (v ChannelMembershipVia) Valid() bool {
	switch v {
	case ChannelMembershipViaInvite, ChannelMembershipViaSelfJoin, ChannelMembershipViaAdded,
		ChannelMembershipViaOperatorStanding, ChannelMembershipViaBreakGlass:
		return true
	default:
		return false
	}
}

// Ordinary reports whether v is an ordinary path into a channel: invite,
// self_join or added. Only a membership made by an ordinary path counts
// toward an agent's grant ceiling. It names the paths that count, so it
// fails closed: operator_standing, break_glass, the empty value of a row
// with no recorded provenance, and any value a later version adds without
// listing it here all answer false.
func (v ChannelMembershipVia) Ordinary() bool {
	switch v {
	case ChannelMembershipViaInvite, ChannelMembershipViaSelfJoin, ChannelMembershipViaAdded:
		return true
	default:
		return false
	}
}

// ChannelMemberV1 is one entry of a channel's member list. AddedBy is the
// principal who added the member; it is omitted when unknown (memberships
// created by the upgrade migration, or added with authentication off).
//
// Name and Kind say what the member is called and whether it is a person or an
// agent. They are optional on the wire so that older fixtures and clients are
// unaffected; the server always fills them. Whether the member is disabled is
// not carried here.
type ChannelMemberV1 struct {
	PrincipalID int64         `json:"principal_id"`
	AddedBy     int64         `json:"added_by,omitempty"`
	CreatedAt   Timestamp     `json:"created_at"`
	Name        string        `json:"name,omitempty"`
	Kind        PrincipalKind `json:"kind,omitempty"`
	// CanDecide is whether the member may decide the channel's approvals
	// (issue #450). It is filled for every human row when the viewer is an
	// operator or channel manager; a plain member sees only their own. It is
	// absent for agents, which never decide. The store keeps it false for a
	// guest (ADR-009; security review F1).
	CanDecide *bool `json:"can_decide,omitempty"`
	// Manages is whether the member is a manager of the channel (ADR-010,
	// issue #697). Every viewer sees it on every human row, false for guests;
	// it is absent for agents.
	Manages *bool `json:"manages,omitempty"`
	// Role is the member's server role: filled for non-guest humans when the
	// caller is an operator or a manager of the channel, so a manager sees why
	// an operator row cannot be removed; absent for other viewers, agents and
	// guests.
	Role PrincipalRole `json:"role,omitempty"`
	// HistoryAfter is the membership's history bound (issue #704, ADR-009
	// §4.3): the id of the last message of the channel at admission, chosen
	// by the server. The member may read messages with a greater id and
	// nothing before, on every read surface: history, direct ids, search,
	// threads, quotes, files, replay, counts and notifications. Absent, or
	// zero, is no bound, which every membership that predates guests has. A
	// guest's memberships always carry one, and conversion keeps it.
	HistoryAfter int64 `json:"history_after,omitempty"`
	// Guest is how the member is rendered while it is a guest: present
	// exactly then, and never derived from the name's text.
	Guest *GuestAttributionV1 `json:"guest,omitempty"`
	// AvatarSHA256 is the content hash of the principal's avatar (issue
	// #974, docs/design/avatars.md), the cache key for GET
	// /v1/principals/{id}/avatar?v=<sha256>. Absent when the principal has
	// none, and from a server that predates avatars; a client then shows its
	// initial. Never derived from the name. An agent never carries one.
	// An explicit "" means the same as absent: no avatar. A server never
	// sends it (omitempty).
	AvatarSHA256 string `json:"avatar_sha256,omitempty"`
	// Via is how the membership was made (ChannelMembershipVia; Permissions
	// V2 B5, issue #3146). It is shown to people only, and of them only to
	// the ones Role is filled for: a person who holds manage_channels, and a
	// person who manages the channel. An agent is never shown it, whatever
	// its manifest grants: an AI administrator that holds manage_channels
	// reads the member list without it, as the manifest answer shows an
	// agent neither its sponsor's standing nor a membership's provenance
	// (GetAgentManifestResponseV1.Suspended). Unlike Role it is a fact about
	// the membership, not the person, so an agent's row carries it for the
	// people who are shown it. Absent for every other viewer, and from a
	// server that predates it. A single-community server never writes
	// break_glass, and a membership made by operator_standing or break_glass
	// never counts toward an agent's grant ceiling
	// (ChannelMembershipVia.Ordinary). Additive.
	Via ChannelMembershipVia `json:"via,omitempty"`
	// Creator is true on the row of the person who made the channel (issue
	// #3257, Permissions V2 B7a-8, D-B7-7; docs/design/permissions-v2/
	// 03-design.md §3.4): the creator decides the channel's ordinary
	// approvals from the start, and a manager sees that here, with the
	// reason. It is present (true) only on that row, and only for the viewers
	// Via is shown to: a person who holds manage_channels or manages the
	// channel; a plain member and an agent never receive it. It is read from
	// the channel's creation record, so it is absent where that does not
	// name a person. It marks provenance only: it does not change can_decide,
	// which a manager may still remove. A client shows "approver since they
	// created it" when it and can_decide are both true. Additive.
	Creator bool `json:"creator,omitempty"`
	// Badges are the profile badges the member wears, as
	// ServerMemberV1.Badges: they belong to the person or agent, not to this
	// membership. Additive.
	Badges []ProfileBadgeV1 `json:"badges,omitempty"`
}

// Validate checks the row's avatar_sha256 (issue #974) and its badges (issue
// #3789), by the rules of ServerMemberV1.Validate. The rest of a row is checked
// by ChannelMembersV1.Validate, which calls this; the REST body's looser rules
// are unchanged.
func (m ChannelMemberV1) Validate() error {
	what := fmt.Sprintf("channel member %d", m.PrincipalID)
	if err := validateAvatarRef(what, m.Kind, m.AvatarSHA256); err != nil {
		return err
	}
	if err := validateRowBadges(m.Badges); err != nil {
		return fmt.Errorf("schema: %s: %w", what, err)
	}
	return nil
}

// ListChannelMembersResponseV1 is the body of GET /v1/channels/{channel}/members.
// Members is always a JSON array, ordered by principal_id.
type ListChannelMembersResponseV1 struct {
	Members []ChannelMemberV1 `json:"members"`
}

// ChannelMembersSchemaV1 is the versioned name identifying the v1 members
// document: a channel's whole member list, as the events socket sends it.
const ChannelMembersSchemaV1 = "conch.channel_members.v1"

// ChannelMembersV1 is a channel's member list as one reader may see it: the
// entries GET /v1/channels/{channel}/members answers that reader with. The
// events socket sends it when the list changes while the socket is open: a
// member added or removed, hidden or renamed (issue #515). Like the roster it
// is the whole state, not a delta, so a reader that misses one loses nothing.
// Members is always a JSON array, ordered by principal_id.
type ChannelMembersV1 struct {
	// Schema is the document discriminator; always ChannelMembersSchemaV1.
	Schema string `json:"schema"`
	// ChannelID references the channel the list describes, by id as the
	// roster names its channel.
	ChannelID int64 `json:"channel_id"`
	// Members lists every member of the channel.
	Members []ChannelMemberV1 `json:"members"`
}

// Validate reports whether the document is structurally well-formed: the v1
// schema name, a positive channel_id, a members list that is a list (empty is
// fine, null is not), and every member listed once, with a positive
// principal_id, a created_at, a name and a known kind. The server always fills
// the name and kind, so this document requires them where the older REST
// body does not. An agent never carries can_decide or avatar_sha256, and an
// avatar_sha256 is a SHA-256 in lowercase hex. A row's badges are checked as
// ServerMemberV1.Validate says. Order is not checked.
//
// Via is not judged. Its vocabulary is client-tolerant, and a client
// validates this document as it arrives (the CLI's event reader), so a value
// a later server sends must be kept, not refused. The server's own check of
// what it stores is ChannelMembershipVia.Valid.
func (d ChannelMembersV1) Validate() error {
	if d.Schema != ChannelMembersSchemaV1 {
		return fmt.Errorf("schema: channel members schema must be %q, got %q", ChannelMembersSchemaV1, d.Schema)
	}
	if d.ChannelID <= 0 {
		return fmt.Errorf("schema: channel members channel_id must be positive, got %d", d.ChannelID)
	}
	if d.Members == nil {
		return errors.New("schema: channel members members must be a list")
	}
	seen := make(map[int64]struct{}, len(d.Members))
	for _, m := range d.Members {
		if m.PrincipalID <= 0 {
			return fmt.Errorf("schema: channel member principal_id must be positive, got %d", m.PrincipalID)
		}
		if _, dup := seen[m.PrincipalID]; dup {
			return fmt.Errorf("schema: channel members lists principal %d more than once", m.PrincipalID)
		}
		seen[m.PrincipalID] = struct{}{}
		if m.CreatedAt.IsZero() {
			return fmt.Errorf("schema: channel member %d created_at is required", m.PrincipalID)
		}
		if strings.TrimSpace(m.Name) == "" {
			return fmt.Errorf("schema: channel member %d name is required", m.PrincipalID)
		}
		if m.Kind != PrincipalHuman && m.Kind != PrincipalAgent {
			return fmt.Errorf("schema: channel member %d kind %q is not one of human, agent", m.PrincipalID, m.Kind)
		}
		if m.Kind == PrincipalAgent && m.CanDecide != nil {
			return fmt.Errorf("schema: channel member %d is an agent and must not carry can_decide", m.PrincipalID)
		}
		if m.Kind == PrincipalAgent && m.Manages != nil {
			return fmt.Errorf("schema: channel member %d is an agent and must not carry manages", m.PrincipalID)
		}
		if m.Kind == PrincipalAgent && m.Role != "" {
			return fmt.Errorf("schema: channel member %d is an agent and must not carry role", m.PrincipalID)
		}
		if m.Kind == PrincipalAgent && m.Creator {
			return fmt.Errorf("schema: channel member %d is an agent and must not carry creator", m.PrincipalID)
		}
		if m.Role != "" && !m.Role.Valid() {
			return fmt.Errorf("schema: channel member %d role %q is not one of operator, member", m.PrincipalID, m.Role)
		}
		if err := m.Validate(); err != nil {
			return err
		}
		if m.HistoryAfter < 0 {
			return fmt.Errorf("schema: channel member %d history_after must not be negative", m.PrincipalID)
		}
		if m.Guest != nil {
			if m.Kind != PrincipalHuman {
				return fmt.Errorf("schema: channel member %d is not human and must not carry guest", m.PrincipalID)
			}
			if m.CanDecide != nil && *m.CanDecide {
				return fmt.Errorf("schema: channel member %d is a guest and cannot carry can_decide true", m.PrincipalID)
			}
			if m.Manages != nil && *m.Manages {
				return fmt.Errorf("schema: channel member %d is a guest and cannot carry manages true", m.PrincipalID)
			}
			if m.Role != "" {
				return fmt.Errorf("schema: channel member %d is a guest and must not carry role", m.PrincipalID)
			}
			if err := m.Guest.Validate(); err != nil {
				return fmt.Errorf("schema: channel member %d: %w", m.PrincipalID, err)
			}
		}
	}
	return nil
}

// PutChannelMemberRequestV1 is the optional body of PUT
// /v1/channels/{channel}/members/{principal_id} (issue #450). With no body,
// or with CanDecide absent, a new member may decide the channel's approvals
// and an existing member keeps what it has. CanDecide sets it either way.
type PutChannelMemberRequestV1 struct {
	CanDecide *bool `json:"can_decide,omitempty"`
	// Manages sets whether the member is a manager of the channel
	// (ADR-010, issue #697). Only an operator may set it: a manager
	// sending Manages (true or false) is refused with 403. When absent, a
	// new member does not manage and an existing member keeps what it has.
	Manages *bool `json:"manages,omitempty"`
	// ConfirmOperatorStanding confirms an operator's join of a private
	// channel by operator standing on a server whose stored member profile
	// is Private (Permissions V2 B6e, issue #3160; D-B6-5): see
	// ErrorCodeOperatorJoinNeedsConfirmation. It is ignored on every other
	// write. Additive.
	ConfirmOperatorStanding bool `json:"confirm_operator_standing,omitempty"`
}

// AddChannelMemberRequestV1 is the body of POST /v1/channels/{channel}/members
// (ADR-010, issue #697): add a person to a channel only if they are not in it
// already. It names the person by Name, for a channel manager who does not
// have the operator's principal list and its ids, or by ID (issue #1206).
// Exactly one is given. An operator may use it too.
//
// The add never changes an existing member: someone already in the channel
// keeps their can_decide and manages, and the answer is 200 with their
// membership as it stands, where a new member gets 201. So an add can never
// take a decide right away, as PUT .../members/{id} with can_decide false
// does for a member it finds there.
//
// A new member does not manage. They decide the channel's approvals only when
// CanDecide is true, which only an operator may send (a manager sending it,
// true or false, is refused with 403): absent or false, they do not.
type AddChannelMemberRequestV1 struct {
	Name      string `json:"name,omitempty"`
	ID        int64  `json:"id,omitempty"`
	CanDecide *bool  `json:"can_decide,omitempty"`
	// ConfirmOperatorStanding is PutChannelMemberRequestV1's: it confirms
	// the caller's own join of a private channel by operator standing on a
	// Private-profile server (issue #3160), and is ignored on every other
	// add. Additive.
	ConfirmOperatorStanding bool `json:"confirm_operator_standing,omitempty"`
}

// ErrorCodeOperatorJoinNeedsConfirmation (HTTP 409): on a server whose
// stored member profile is Private, a PUT or POST to a private channel's
// members would add the caller themselves on operator standing (via
// operator_standing: the caller does not manage the channel by its own
// rules, and holds manage_channels or is an owner), and the request did not
// carry confirm_operator_standing true (Permissions V2 B6e, issue #3160;
// docs/design/permissions-v2/03-design.md §3.7, §4.4; D-B6-5). Nothing was
// written. Sending the request again with the confirmation adds the caller,
// and the channel's managers (or, with none, the owners) are told, as for
// every membership written on standing (issue #3158). The confirmation is
// keyed on the stored profile alone: Community, Workplace, custom and no
// stored profile need none, nor does an add of someone else, an ordinary
// join, or a public channel.
//
// POST /v1/channels/{channel}/join answers it too (issue #3220): the
// caller's own join, on operator standing, of a channel public only on
// standing (made public by an operator rather than by its own manager), on a
// Private-profile server, without JoinChannelRequestV1's
// confirm_operator_standing. A channel public by its own rules needs none.
const ErrorCodeOperatorJoinNeedsConfirmation = "operator_join_needs_confirmation"

// Validate reports whether exactly one of Name and ID is given, and Name, when
// it is, meets the person-name rule.
func (r AddChannelMemberRequestV1) Validate() error {
	switch {
	case r.ID < 0:
		return errors.New("schema: id must be a positive principal id")
	case r.ID > 0 && r.Name != "":
		return errors.New("schema: give a name or an id, not both")
	case r.ID > 0:
		return nil
	case r.Name == "":
		return errors.New("schema: give a name or an id")
	}
	return CreatePrincipalRequest{Kind: PrincipalHuman, Name: r.Name}.Validate()
}
