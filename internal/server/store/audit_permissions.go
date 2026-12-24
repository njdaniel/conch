package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// The permission audit view's reads (Permissions V2 B7a-4, issue #3253;
// docs/design/permissions-v2/03-design.md §7 items 4 and 7). The server owns
// the table from a category to its actions (internal/server
// audit_permissions.go); the store only reads rows by action, newest first,
// and counts. Every statement here is constant SQL with placeholders: the
// actions are bound as parameters, never written into the text.

// memberMadeInviteSQL is true for an audit row whose subject is an invite
// ("invite:<id>", inviteSubject) made by a member: a principal who is a
// member now (role member, not an owner), or who was one when the invite was
// made, so a member later promoted to operator still shows. The role then is
// read from the maker's principal_role_changed rows (detail
// "from=<role> to=<role> owner=<bool> …", roles.go): the last one at or
// before the invite's creation says where it left them, and without one the
// first one after says where they started. A maker with no role change at
// all is judged by the role now. The id is read from the subject so the
// lookup is by the invites primary key, and the subject is compared whole so
// "invite:07" or "invite:7x" names no invite. The subqueries run only for a
// maker who is not a member now (OR stops at the first true term).
const memberMadeInviteSQL = `EXISTS (SELECT 1 FROM invites i JOIN principals p ON p.id = i.created_by
	WHERE i.id = CAST(substr(a.subject, 8) AS INTEGER) AND a.subject = 'invite:' || i.id
	AND ((p.role = 'member' AND p.owner = 0) OR COALESCE(
		(SELECT r.detail LIKE '% to=member owner=false%' FROM audit_events r
		 WHERE r.action = '` + AuditPrincipalRoleChanged + `' AND r.subject = 'principal:' || p.id AND r.created_at <= i.created_at
		 ORDER BY r.id DESC LIMIT 1),
		(SELECT r.detail LIKE 'from=member %' FROM audit_events r
		 WHERE r.action = '` + AuditPrincipalRoleChanged + `' AND r.subject = 'principal:' || p.id AND r.created_at > i.created_at
		 ORDER BY r.id ASC LIMIT 1),
		0)))`

// memberActorSQL is true for an audit row whose actor is a member
// ("principal:<id>"): role member and not an owner, as the principal is now.
const memberActorSQL = `EXISTS (SELECT 1 FROM principals p
	WHERE p.id = CAST(substr(a.actor, 11) AS INTEGER) AND a.actor = 'principal:' || p.id
	AND p.role = 'member' AND p.owner = 0)`

// PermissionAuditQuery selects the rows of one page of the permission audit
// view. A row is selected when its action is in Actions, or when its action
// is in MemberLinkActions and its subject is an invite a member made
// (memberMadeInviteSQL). Before, when positive, keeps only ids below it.
type PermissionAuditQuery struct {
	Actions           []string
	MemberLinkActions []string
	Before            int64
	Limit             int
}

// ListPermissionAuditEvents returns up to q.Limit audit rows q selects,
// newest (highest id) first. A query that selects no action returns no rows.
func (s *Store) ListPermissionAuditEvents(ctx context.Context, q PermissionAuditQuery) ([]AuditEvent, error) {
	if q.Limit <= 0 {
		return nil, fmt.Errorf("store: list permission audit events: limit must be positive, got %d", q.Limit)
	}
	if q.Before < 0 {
		return nil, fmt.Errorf("store: list permission audit events: before must not be negative, got %d", q.Before)
	}
	var match []string
	var args []any
	if len(q.Actions) > 0 {
		match = append(match, "a.action IN ("+placeholders(len(q.Actions))+")")
		for _, a := range q.Actions {
			args = append(args, a)
		}
	}
	if len(q.MemberLinkActions) > 0 {
		match = append(match, "(a.action IN ("+placeholders(len(q.MemberLinkActions))+") AND "+memberMadeInviteSQL+")")
		for _, a := range q.MemberLinkActions {
			args = append(args, a)
		}
	}
	if len(match) == 0 {
		return []AuditEvent{}, nil
	}
	query := `SELECT a.id, a.actor, a.action, a.subject, a.detail, a.created_at, COALESCE(a.sponsor, '')
		FROM audit_events a WHERE (` + strings.Join(match, " OR ") + `)` // #nosec G202 -- constant fragments and placeholders only; every value is in args
	if q.Before > 0 {
		query += ` AND a.id < ?`
		args = append(args, q.Before)
	}
	query += ` ORDER BY a.id DESC LIMIT ?`
	args = append(args, q.Limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list permission audit events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	events := []AuditEvent{}
	for rows.Next() {
		var e AuditEvent
		var createdAt int64
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Subject, &e.Detail, &createdAt, &e.Sponsor); err != nil {
			return nil, fmt.Errorf("store: list permission audit events: %w", err)
		}
		e.CreatedAt = time.UnixMilli(createdAt)
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list permission audit events: %w", err)
	}
	return events, nil
}

// CountMemberChannelsCreated is how many channel_created rows have a
// created_at after since and at or before until, and an actor who is a
// member now (memberActorSQL): the permission audit view's
// member_channels_created_7d, with since seven days before until.
func (s *Store) CountMemberChannelsCreated(ctx context.Context, since, until time.Time) (int64, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_events a
		 WHERE a.action = ? AND a.created_at > ? AND a.created_at <= ? AND `+memberActorSQL,
		AuditChannelCreated, since.UnixMilli(), until.UnixMilli()).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count member channels created: %w", err)
	}
	return n, nil
}

// placeholders is n comma-separated "?".
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
