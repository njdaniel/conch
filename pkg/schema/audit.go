package schema

import (
	"fmt"
	"strconv"
	"strings"
)

// AuditEventSchemaV1 is the schema name carried by every exported audit event.
const AuditEventSchemaV1 = "conch.audit_event.v1"

// AuditEventV1 is one entry of the append-only audit trail as GET /v1/audit
// exports it: one object per line of an application/x-ndjson stream, in
// ascending id order. Rows are exported as stored. Subject and Detail are
// always present, empty when the row has none.
type AuditEventV1 struct {
	Schema    string    `json:"schema"`
	ID        int64     `json:"id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Subject   string    `json:"subject"`
	Detail    string    `json:"detail"`
	CreatedAt Timestamp `json:"created_at"`
	// Sponsor is the second identity of an agent's act (dual-identity audit;
	// Permissions V2 B5, issue #3146, docs/design/permissions-v2/03-design.md
	// §5.0): the agent is the Actor, and Sponsor is the human accountable
	// for it, in the form Actor has, "principal:<id>". It is the sponsor as
	// it was when the row was written, stored with the row and never looked
	// up at export, so reassigning an agent rewrites no history.
	//
	// Absent on every row whose actor is not an agent, and on every row
	// written before sponsors were recorded: an agent's older rows have
	// none. A row never carries one for any other reason, so its presence
	// alone says the actor was an agent. A row that carries one therefore
	// has a principal for its actor, "principal:<id>", and that principal is
	// not the sponsor: an agent is never a sponsor, so no row names one
	// principal as both (Validate checks the two). It is the last key of the
	// line: the seven keys every row has keep the order they were published
	// in. Additive.
	Sponsor string `json:"sponsor,omitempty"`
}

// auditPrincipalPrefix starts the form a principal takes in an audit row's
// actor and sponsor: "principal:<id>".
const auditPrincipalPrefix = "principal:"

// validAuditPrincipal reports whether s is "principal:<id>" with a positive
// id in plain decimal: no sign, no leading zero, nothing after it.
func validAuditPrincipal(s string) bool {
	digits, ok := strings.CutPrefix(s, auditPrincipalPrefix)
	if !ok || digits == "" || digits[0] == '0' {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	// Only its size is left to check: an id is an int64.
	_, err := strconv.ParseInt(digits, 10, 64)
	return err == nil
}

// Validate reports whether the event is structurally well-formed: the v1
// schema name, a positive id, an action and a time. Actor, subject and detail
// are free text the trail keeps as written, so their content is not judged.
// Sponsor is not free text: when present it is "principal:<id>" with a
// positive id. A row with a sponsor is an agent's act, so its actor is then
// judged too: it is "principal:<id>" in the same form, and it is not the
// sponsor.
func (e AuditEventV1) Validate() error {
	if e.Schema != AuditEventSchemaV1 {
		return fmt.Errorf("schema: audit event schema must be %q, got %q", AuditEventSchemaV1, e.Schema)
	}
	if e.ID <= 0 {
		return fmt.Errorf("schema: audit event id must be positive, got %d", e.ID)
	}
	if e.Action == "" {
		return fmt.Errorf("schema: audit event %d has no action", e.ID)
	}
	if e.CreatedAt.IsZero() {
		return fmt.Errorf("schema: audit event %d has no created_at", e.ID)
	}
	if e.Sponsor == "" {
		return nil
	}
	if !validAuditPrincipal(e.Sponsor) {
		return fmt.Errorf("schema: audit event %d sponsor must be %q followed by a positive id, got %q", e.ID, auditPrincipalPrefix, e.Sponsor)
	}
	if !validAuditPrincipal(e.Actor) {
		return fmt.Errorf("schema: audit event %d names a sponsor, so its actor must be %q followed by a positive id, got %q", e.ID, auditPrincipalPrefix, e.Actor)
	}
	if e.Sponsor == e.Actor {
		return fmt.Errorf("schema: audit event %d names its actor %q as its own sponsor", e.ID, e.Actor)
	}
	return nil
}
