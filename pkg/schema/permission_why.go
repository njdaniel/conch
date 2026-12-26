package schema

import (
	"encoding/json"
	"fmt"
)

// Who can, and why (Permissions V2 B7a-2, issue #3251;
// docs/design/permissions-v2/03-design.md §7 items 5 and 8, decisions
// D-B7-1 and D-B7-2): GET /v1/permissions/why?principal=<id>&action=<a>
// [&channel=<id>] answers whether a person or an agent may do one action now,
// and the chain of rules behind the answer. The server computes the chain
// with the functions that decide the action, so it never disagrees with
// what the action's own route would answer. The answer is additive: a REST
// body with no schema-name field, versioned by its V1 suffix.

// PermissionWhyAction names what who-can-and-why is asked about (D-B7-2):
// every catalog permission (Permissions), by its own name, and the channel
// acts below, which need a channel. There is no DM or call action, and none
// is ever added (ADR-017 D3, D10; 03 §7 item 5): a request naming one is
// refused like any name the server does not know. Closed on the server and
// client-tolerant on the wire: a client shows a later action by its name.
type PermissionWhyAction string

// The actions of who-can-and-why. The first thirteen are the catalog, each
// spelled as its Permission (TestPermissionWhyActionsAreTheCatalog pins
// that); the rest are the channel acts, which need a channel.
const (
	PermissionWhyCreatePublicChannels  PermissionWhyAction = "create_public_channels"
	PermissionWhyCreatePrivateChannels PermissionWhyAction = "create_private_channels"
	PermissionWhyMakeMemberLinks       PermissionWhyAction = "make_member_links"
	PermissionWhySeeMemberDirectory    PermissionWhyAction = "see_member_directory"
	PermissionWhyUseVoice              PermissionWhyAction = "use_voice"
	PermissionWhyShareScreen           PermissionWhyAction = "share_screen"
	PermissionWhyManageMembers         PermissionWhyAction = "manage_members"
	PermissionWhyActAsMembers          PermissionWhyAction = "act_as_members"
	PermissionWhyManageChannels        PermissionWhyAction = "manage_channels"
	PermissionWhyChangeServerSettings  PermissionWhyAction = "change_server_settings"
	PermissionWhyReadAuditLog          PermissionWhyAction = "read_audit_log"
	PermissionWhyUseCamera             PermissionWhyAction = "use_camera"
	// PermissionWhyCreateTemporaryRooms is row 13 of the catalog (#3230).
	PermissionWhyCreateTemporaryRooms PermissionWhyAction = "create_temporary_rooms"

	// PermissionWhyRead: read the channel's messages.
	PermissionWhyRead PermissionWhyAction = "read"
	// PermissionWhyPost: post a message to the whole channel.
	PermissionWhyPost PermissionWhyAction = "post"
	// PermissionWhyJoinVoice: join the channel's voice room.
	PermissionWhyJoinVoice PermissionWhyAction = "join_voice"
	// PermissionWhyTalk: speak in the channel's voice room. Today everyone
	// who may join may speak, so it answers as join_voice does.
	PermissionWhyTalk PermissionWhyAction = "talk"
	// PermissionWhyShareScreenIn: share a screen in the channel's voice room.
	PermissionWhyShareScreenIn PermissionWhyAction = "share_screen_in"
	// PermissionWhyUseCameraIn: turn a camera on in the channel's voice room.
	PermissionWhyUseCameraIn PermissionWhyAction = "use_camera_in"
	// PermissionWhyManageChannel: administer the channel (its members, its
	// settings), as a channel manager or a holder of manage_channels.
	PermissionWhyManageChannel PermissionWhyAction = "manage_channel"
	// PermissionWhyDecideApprovals: decide the channel's approvals.
	PermissionWhyDecideApprovals PermissionWhyAction = "decide_approvals"
)

// PermissionWhyActions is the vocabulary in wire order: the catalog in its
// order, then the channel acts.
func PermissionWhyActions() []PermissionWhyAction {
	return []PermissionWhyAction{
		PermissionWhyCreatePublicChannels, PermissionWhyCreatePrivateChannels, PermissionWhyMakeMemberLinks,
		PermissionWhySeeMemberDirectory, PermissionWhyUseVoice, PermissionWhyShareScreen, PermissionWhyManageMembers,
		PermissionWhyActAsMembers, PermissionWhyManageChannels, PermissionWhyChangeServerSettings,
		PermissionWhyReadAuditLog, PermissionWhyUseCamera, PermissionWhyCreateTemporaryRooms,
		PermissionWhyRead, PermissionWhyPost, PermissionWhyJoinVoice, PermissionWhyTalk,
		PermissionWhyShareScreenIn, PermissionWhyUseCameraIn, PermissionWhyManageChannel,
		PermissionWhyDecideApprovals,
	}
}

// Valid reports whether a is an action this server explains.
func (a PermissionWhyAction) Valid() bool {
	switch a {
	case PermissionWhyCreatePublicChannels, PermissionWhyCreatePrivateChannels, PermissionWhyMakeMemberLinks,
		PermissionWhySeeMemberDirectory, PermissionWhyUseVoice, PermissionWhyShareScreen, PermissionWhyManageMembers,
		PermissionWhyActAsMembers, PermissionWhyManageChannels, PermissionWhyChangeServerSettings,
		PermissionWhyReadAuditLog, PermissionWhyUseCamera, PermissionWhyCreateTemporaryRooms,
		PermissionWhyRead, PermissionWhyPost, PermissionWhyJoinVoice, PermissionWhyTalk,
		PermissionWhyShareScreenIn, PermissionWhyUseCameraIn, PermissionWhyManageChannel,
		PermissionWhyDecideApprovals:
		return true
	default:
		return false
	}
}

// ChannelAct reports whether a is one of the channel acts, which need a
// channel: an action this server explains that is not a catalog permission.
func (a PermissionWhyAction) ChannelAct() bool {
	return a.Valid() && !Permission(a).Valid()
}

// PermissionWhyLinkKind names the rule one link of the chain reports
// (D-B7-2). Closed and client-tolerant: a client shows a later kind by its
// name and its detail.
type PermissionWhyLinkKind string

const (
	// PermissionWhyLinkRoleCell: the cell of the principal's role column in
	// the permissions document, for one permission.
	PermissionWhyLinkRoleCell PermissionWhyLinkKind = "role_cell"
	// PermissionWhyLinkOwner: the owner mark, which holds every permission
	// and skips the brakes.
	PermissionWhyLinkOwner PermissionWhyLinkKind = "owner"
	// PermissionWhyLinkBrake: a per-person brake (the voice or invite
	// permission an operator switches off).
	PermissionWhyLinkBrake PermissionWhyLinkKind = "brake"
	// PermissionWhyLinkChannelMembership: membership of the channel, and a
	// right the membership carries (deciding approvals).
	PermissionWhyLinkChannelMembership PermissionWhyLinkKind = "channel_membership"
	// PermissionWhyLinkPostingRule: the channel's posting rule and whether
	// it is archived.
	PermissionWhyLinkPostingRule PermissionWhyLinkKind = "posting_rule"
	// PermissionWhyLinkManagerStanding: the channel manager right.
	PermissionWhyLinkManagerStanding PermissionWhyLinkKind = "manager_standing"
	// PermissionWhyLinkRoomOwnerStanding: a temporary room's owner right.
	// Reserved for Permissions V2 B3; no answer carries it before then.
	PermissionWhyLinkRoomOwnerStanding PermissionWhyLinkKind = "room_owner_standing"
	// PermissionWhyLinkManifestGrant: what an agent's manifest grants.
	PermissionWhyLinkManifestGrant PermissionWhyLinkKind = "manifest_grant"
	// PermissionWhyLinkSponsorCeiling: whether an agent's sponsor may
	// sponsor it now; an agent whose sponsor may not holds nothing.
	PermissionWhyLinkSponsorCeiling PermissionWhyLinkKind = "sponsor_ceiling"
	// PermissionWhyLinkSuspendedGrant: whether the sponsor's ceiling
	// suspends a grant the manifest lists.
	PermissionWhyLinkSuspendedGrant PermissionWhyLinkKind = "suspended_grant"
)

// Valid reports whether k is a link kind this server knows.
func (k PermissionWhyLinkKind) Valid() bool {
	switch k {
	case PermissionWhyLinkRoleCell, PermissionWhyLinkOwner, PermissionWhyLinkBrake,
		PermissionWhyLinkChannelMembership, PermissionWhyLinkPostingRule, PermissionWhyLinkManagerStanding,
		PermissionWhyLinkRoomOwnerStanding, PermissionWhyLinkManifestGrant, PermissionWhyLinkSponsorCeiling,
		PermissionWhyLinkSuspendedGrant:
		return true
	default:
		return false
	}
}

// PermissionWhyLinkV1 is one link of the chain: which rule, whether it is
// satisfied, and a sentence saying so. Detail never names another person's
// credential, recovery state or private settings, and never names a channel:
// the channel asked about is "this channel".
type PermissionWhyLinkV1 struct {
	Kind   PermissionWhyLinkKind `json:"kind"`
	Holds  bool                  `json:"holds"`
	Detail string                `json:"detail"`
}

// PermissionWhyResponseV1 answers GET /v1/permissions/why. Principal is the
// principal asked about (the caller when none was named), Action the action
// as asked, and Channel the channel as asked, absent for a catalog
// permission. Chain is the rules the decision went through, in the order the
// action's route applies them; Allowed is true exactly when every link
// holds. A chain stops at a link whose failure ends the decision before
// anything more about the channel is learned (not being a member of it).
// Never empty.
type PermissionWhyResponseV1 struct {
	Allowed   bool                  `json:"allowed"`
	Action    PermissionWhyAction   `json:"action"`
	Principal int64                 `json:"principal"`
	Channel   int64                 `json:"channel,omitempty"`
	Chain     []PermissionWhyLinkV1 `json:"chain"`
}

// MarshalJSON writes Chain as [] when nil, never null.
func (r PermissionWhyResponseV1) MarshalJSON() ([]byte, error) {
	type wire PermissionWhyResponseV1
	w := wire(r)
	if w.Chain == nil {
		w.Chain = []PermissionWhyLinkV1{}
	}
	return json.Marshal(w)
}

// Validate reports whether r is a well-formed answer: an action and a
// principal, a channel exactly for a channel act this server knows, a
// non-empty chain of links with a kind and a detail each, and Allowed equal
// to every link holding. Unknown actions and link kinds are accepted (the
// vocabularies are client-tolerant).
func (r PermissionWhyResponseV1) Validate() error {
	if r.Action == "" {
		return fmt.Errorf("schema: permission why answer has no action")
	}
	if r.Principal <= 0 {
		return fmt.Errorf("schema: permission why principal must be positive, got %d", r.Principal)
	}
	if r.Channel < 0 {
		return fmt.Errorf("schema: permission why channel must not be negative, got %d", r.Channel)
	}
	if r.Action.Valid() && r.Action.ChannelAct() != (r.Channel > 0) {
		return fmt.Errorf("schema: permission why action %q and channel %d do not agree", r.Action, r.Channel)
	}
	if len(r.Chain) == 0 {
		return fmt.Errorf("schema: permission why answer has an empty chain")
	}
	all := true
	for i, l := range r.Chain {
		if l.Kind == "" {
			return fmt.Errorf("schema: permission why link %d has no kind", i)
		}
		if l.Detail == "" {
			return fmt.Errorf("schema: permission why link %d has no detail", i)
		}
		all = all && l.Holds
	}
	if all != r.Allowed {
		return fmt.Errorf("schema: permission why allowed is %t but its chain says %t", r.Allowed, all)
	}
	return nil
}
