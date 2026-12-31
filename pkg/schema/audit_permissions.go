package schema

import "fmt"

// The permission audit view (Permissions V2 B7a-4, issue #3253;
// docs/design/permissions-v2/03-design.md §7 item 7, decisions D-B7-4 and
// D-B7-6): GET /v1/audit/permissions?category=<c>&before=<id>&limit=<n>
// answers one page of the audit trail, newest first, narrowed to the rows of
// one category of permission change. The rows are the export's own
// AuditEventV1, unchanged: the route has the export's guard (read_audit_log),
// so it shows what the export shows and redacts nothing more.

// PermissionAuditCategory names one filter of the permission audit view. The
// server owns the table from a category to the audit actions it holds; a
// client sends a category and shows the rows it gets back. The vocabulary is
// closed on the server, which refuses a category it does not know with 400,
// and client-tolerant on the wire: a later category (temporary_rooms filling
// up, a later phase's own) is shown by its name by a client built before it.
type PermissionAuditCategory string

const (
	// PermissionAuditPermissions: the permissions document and how the
	// server began. Cell, preset and limit changes (permissions_changed),
	// the setup choice, the freeze of an existing server's document, the
	// member profile, and role changes.
	PermissionAuditPermissions PermissionAuditCategory = "permissions"
	// PermissionAuditBrakes: an operator's per-person switches, the invite
	// permission (may_invite), the voice permission and the DM permission.
	PermissionAuditBrakes PermissionAuditCategory = "brakes"
	// PermissionAuditAgents: agent manifests and their scope requests,
	// sponsors set and reassigned, grants suspended and restored by the
	// sponsor ceiling, an agent paused when its sponsor is lost, and AI
	// administrators made, changed and revoked.
	PermissionAuditAgents PermissionAuditCategory = "agents"
	// PermissionAuditMemberLinks: links made by members (Q11's filter, in
	// place of a notice per link): a member link made, closed, suspended or
	// resumed whose maker is a member, not an operator or an owner, now or
	// when the link was made, and the rows of link requests.
	PermissionAuditMemberLinks PermissionAuditCategory = "member_links"
	// PermissionAuditOperatorStanding: an operator joining a private channel,
	// or being given its management, by operator standing (Permissions V2
	// B6c, design §3.7).
	PermissionAuditOperatorStanding PermissionAuditCategory = "operator_standing"
	// PermissionAuditTemporaryRooms: changes to temporary rooms and to their
	// settings (Permissions V2 B3).
	PermissionAuditTemporaryRooms PermissionAuditCategory = "temporary_rooms"
	// PermissionAuditAll: every row of every other category.
	PermissionAuditAll PermissionAuditCategory = "all"
)

// Valid reports whether c is a category this server knows.
func (c PermissionAuditCategory) Valid() bool {
	switch c {
	case PermissionAuditPermissions, PermissionAuditBrakes, PermissionAuditAgents,
		PermissionAuditMemberLinks, PermissionAuditOperatorStanding, PermissionAuditTemporaryRooms,
		PermissionAuditAll:
		return true
	default:
		return false
	}
}

// Bounds of the permission audit view's pages.
const (
	// DefaultPermissionAuditLimit is the page size when none is asked for.
	DefaultPermissionAuditLimit = 50
	// MaxPermissionAuditLimit is the largest page.
	MaxPermissionAuditLimit = 200
	// PermissionAuditActivityWindowSeconds is the window the activity
	// counts look back over: seven days, ending when the page is answered.
	PermissionAuditActivityWindowSeconds = 7 * 24 * 60 * 60
)

// PermissionAuditAgentsHelp is the agents category's help text. The bound on
// an agent's media rows (design §5.2, "The bound"; issue #3246) is linked
// from here once agent voice and video (B4) have landed; until then the
// category says only what it holds.
const PermissionAuditAgentsHelp = "Agent manifests, scope requests, sponsors, and grants the sponsor ceiling suspends or restores."

// PermissionAuditActivityV1 is the activity the permission audit view counts
// (decision D-B7-6, design §7 item 4): numbers a warnings list cannot carry.
// A count named _7d is over the seven days before the answer
// (PermissionAuditActivityWindowSeconds). Later counts are added as optional
// fields.
type PermissionAuditActivityV1 struct {
	// MemberChannelsCreated7d is how many channels members made in the last
	// seven days: the channel_created rows of that window whose actor is a
	// member now, not an operator or an owner (the role now: a member since
	// promoted is not counted). A page shows it as "Members created N
	// channels this week".
	MemberChannelsCreated7d int64 `json:"member_channels_created_7d"`
	// TemporaryRoomsOpen is how many temporary rooms are open now, invite-only
	// ones included (issue #3258). A page shows it as "N temporary rooms are
	// open" when it is above 0. Absent, the server did not count them.
	TemporaryRoomsOpen *int64 `json:"temporary_rooms_open,omitempty"`
}

// PermissionAuditPageV1 is one page of the permission audit view, the answer
// to GET /v1/audit/permissions. Events are newest first, at most the limit
// asked for. NextBefore is the id to pass as the next request's before; it is
// present only when there may be more. Producers send an empty slice, not
// nil. Category is the category the page holds, as asked (all when none
// was). Activity is the activity counts, which the server sends on every
// page, the same whatever the category and the cursor; optional, so that a
// later producer may leave out what it cannot count.
type PermissionAuditPageV1 struct {
	Category   PermissionAuditCategory    `json:"category"`
	Events     []AuditEventV1             `json:"events"`
	NextBefore int64                      `json:"next_before,omitempty"`
	Activity   *PermissionAuditActivityV1 `json:"activity,omitempty"`
}

// Validate reports whether the page is well formed: a category, every event
// valid, newest first with no id twice, a cursor that is not negative and
// lies at or below the last event's id, and counts that are not negative.
// The category is not judged against Valid: a client shows one it does not
// know by its name.
func (p PermissionAuditPageV1) Validate() error {
	if p.Category == "" {
		return fmt.Errorf("schema: permission audit page has no category")
	}
	if p.NextBefore < 0 {
		return fmt.Errorf("schema: permission audit page next_before must not be negative, got %d", p.NextBefore)
	}
	for i, e := range p.Events {
		if err := e.Validate(); err != nil {
			return fmt.Errorf("schema: permission audit page event %d: %w", i, err)
		}
		if i > 0 && e.ID >= p.Events[i-1].ID {
			return fmt.Errorf("schema: permission audit page events must be newest first, got id %d after %d", e.ID, p.Events[i-1].ID)
		}
	}
	if p.NextBefore > 0 && len(p.Events) > 0 && p.NextBefore > p.Events[len(p.Events)-1].ID {
		return fmt.Errorf("schema: permission audit page next_before %d is above its last event %d", p.NextBefore, p.Events[len(p.Events)-1].ID)
	}
	if p.Activity != nil && p.Activity.MemberChannelsCreated7d < 0 {
		return fmt.Errorf("schema: permission audit activity member_channels_created_7d must not be negative, got %d", p.Activity.MemberChannelsCreated7d)
	}
	if p.Activity != nil && p.Activity.TemporaryRoomsOpen != nil && *p.Activity.TemporaryRoomsOpen < 0 {
		return fmt.Errorf("schema: permission audit activity temporary_rooms_open must not be negative, got %d", *p.Activity.TemporaryRoomsOpen)
	}
	return nil
}
