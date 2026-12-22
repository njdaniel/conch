package schema

import (
	"errors"
	"fmt"
	"strings"
)

// The limits block of the permissions document (Permissions V2 B6, issue
// #3156; docs/design/permissions-v2/03-design.md §3.3, 04-multi-community.md
// §3.6 and §5.4; ADR-014 amendment B6-D). The limits an owner relies on were
// constants and host flags, invisible in the document; the block shows each
// one, and an owner (or a holder of change_server_settings) may lower it
// under the host's ceiling. Everything here is additive: a client from
// before the block ignores it, and no published fixture changes.
//
// The normalisation rule, at every layer (host flag, stored value): 0 means
// none allowed, an absent value means the default, and a value the server
// cannot read refuses the act it bounds (fail closed). 0 is never read as
// "the default" or "no bound".

// PermissionLimit names one limit of the limits block. The vocabulary is
// closed on the server, which refuses an unknown value in a write, and
// client-tolerant: a client shows a limit it does not know by its name and
// never sends one. Later phases add values (the lifetime channel cap came
// with #3157; the temporary-room quotas come with B3) at the end, in
// PermissionLimits and in Vocabularies.
type PermissionLimit string

const (
	// LimitMemberLinkAllowance: how many open member links (and v1 personal
	// invites) one person who may make them can hold at once. Its ceiling is
	// the host flag --invite-allowance (CONCHD_INVITE_ALLOWANCE). A holder of
	// manage_members is not bounded by it.
	LimitMemberLinkAllowance PermissionLimit = "member_link_allowance"
	// LimitMemberLinksPerHour: how many member links one person may make in
	// an hour. Its ceiling is the compiled bound, which has no host flag.
	LimitMemberLinksPerHour PermissionLimit = "member_links_per_hour"
	// LimitChannelsPerDay: how many channels one member may create in a day.
	// Its ceiling is the compiled bound, which has no host flag. A holder of
	// manage_channels is not bounded by it.
	LimitChannelsPerDay PermissionLimit = "channels_per_day"
	// LimitChannelsPerMember: how many channels one member may create over
	// their lifetime on this server, archived channels included (issue
	// #3157). Its ceiling is the host flag --channels-per-member
	// (CONCHD_CHANNELS_PER_MEMBER), which is unset by default: then the
	// host does not bound it and Ceiling is absent. It is the one limit with
	// an unbounded state: a server that had history when it was upgraded to
	// B6 has no cap until a writer sets one (ADR-014 amendment D-B6-1), and
	// then Default and Effective are absent. A holder of manage_channels is
	// not bounded by it.
	LimitChannelsPerMember PermissionLimit = "channels_per_member"
)

// PermissionLimits is every limit, in the order the block lists them.
var PermissionLimits = []PermissionLimit{
	LimitMemberLinkAllowance, LimitMemberLinksPerHour, LimitChannelsPerDay, LimitChannelsPerMember,
}

// Valid reports whether l is a known limit.
func (l PermissionLimit) Valid() bool {
	switch l {
	case LimitMemberLinkAllowance, LimitMemberLinksPerHour, LimitChannelsPerDay, LimitChannelsPerMember:
		return true
	default:
		return false
	}
}

// MaxPermissionLimitValue is the largest value a write may give a limit,
// whatever its ceiling: it keeps the arithmetic finite for a limit that has
// no ceiling. A value above the limit's ceiling is refused before this
// matters (409 limit_above_ceiling).
const MaxPermissionLimitValue = 1_000_000

// MaxPermissionLimitChanges is the most limits one PUT /v1/permissions may
// set or clear.
const MaxPermissionLimitChanges = 16

// ErrorCodeLimitAboveCeiling (HTTP 409): a PUT /v1/permissions set a limit
// above its ceiling, the bound the host sets (PermissionLimitV1.Ceiling).
// Nothing was written. The message names the limit and the ceiling.
const ErrorCodeLimitAboveCeiling = "limit_above_ceiling"

// ErrorCodeChannelCapReached (HTTP 409): a member bounded by
// channels_per_member (LimitChannelsPerMember) has created as many channels
// as it allows, archived ones included, so POST /v1/channels made none.
// Waiting does not cure it: archiving or deleting a channel refunds nothing,
// and only a writer of the permissions document raising the limit, or
// clearing it, does. The message names the cap and the count. Issue #3157.
const ErrorCodeChannelCapReached = "channel_cap_reached"

// PermissionLimitV1 is one limit in the limits block.
//
//   - Limit names it.
//   - Value is the value an owner stored, when one is stored; absent when
//     the limit reads its default. 0 is a stored value: none allowed.
//   - Default is what the limit is when no value is stored. In single mode
//     it is the host's value (the flag, or the compiled bound where there is
//     no flag), so that an upgrade, which stores nothing, changes no answer;
//     channels_per_member's is 10, or none (absent) on a server upgraded
//     with history (LimitChannelsPerMember).
//   - Effective is the bound the server enforces now: the smaller of Value
//     (or Default when absent) and Ceiling. Absent only where neither
//     bounds the limit: no bound applies.
//   - Ceiling is the most a writer may set (04-multi-community.md §5.4): the
//     host flag, or the compiled bound where there is no flag. Absent for a
//     limit the host does not bound.
//
// An absent Default or Effective is "no bound", never 0: 0 is none allowed.
// Only channels_per_member is ever unbounded.
type PermissionLimitV1 struct {
	Limit     PermissionLimit `json:"limit"`
	Value     *int64          `json:"value,omitempty"`
	Default   *int64          `json:"default,omitempty"`
	Effective *int64          `json:"effective,omitempty"`
	Ceiling   *int64          `json:"ceiling,omitempty"`
}

// PermissionLimitChangeV1 sets or clears one limit in a PUT
// /v1/permissions. Exactly one of Value and Clear is given: Value stores
// that value (0 is none allowed, never "the default"), and Clear removes the
// stored value, so the limit reads its default again. A value above the
// limit's ceiling is 409 limit_above_ceiling.
type PermissionLimitChangeV1 struct {
	Limit PermissionLimit `json:"limit"`
	Value *int64          `json:"value,omitempty"`
	Clear bool            `json:"clear,omitempty"`
}

// validateLimitChanges checks the limits of a PUT on their own: 1 to
// MaxPermissionLimitChanges entries, each a known limit named once, with
// exactly one of value and clear, and a value from 0 to
// MaxPermissionLimitValue. The ceilings are the server's to check.
func validateLimitChanges(cs []PermissionLimitChangeV1) error {
	if len(cs) == 0 || len(cs) > MaxPermissionLimitChanges {
		return fmt.Errorf("schema: limits must have 1 to %d entries", MaxPermissionLimitChanges)
	}
	seen := make(map[PermissionLimit]bool, len(cs))
	for i, c := range cs {
		if !c.Limit.Valid() {
			return fmt.Errorf("schema: limits[%d].limit must be one of: %s", i, strings.Join(Vocabularies["PermissionLimit"], ", "))
		}
		if seen[c.Limit] {
			return fmt.Errorf("schema: limits[%d] sets %s a second time", i, c.Limit)
		}
		seen[c.Limit] = true
		if (c.Value != nil) == c.Clear {
			return fmt.Errorf("schema: limits[%d] must give exactly one of value and clear", i)
		}
		if c.Value != nil && (*c.Value < 0 || *c.Value > MaxPermissionLimitValue) {
			return fmt.Errorf("schema: limits[%d].value must be from 0 to %d", i, MaxPermissionLimitValue)
		}
	}
	return nil
}

// errNoPermissionsChange is Validate's refusal of a PUT that names none, or
// more than one, of its four kinds of change.
var errNoPermissionsChange = errors.New("schema: exactly one of changes, preset, limits and profile must be set")
