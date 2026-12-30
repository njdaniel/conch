package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Agents the audit log has in voice (Permissions V2 B4h, issue #3246;
// docs/design/permissions-v2/03-design.md §5.2, "Restart reconciliation").

// OpenVoiceJoin is an agent's voice_joined row that no later voice_joined or
// voice_left of the same agent in the same channel follows.
type OpenVoiceJoin struct {
	PrincipalID, ChannelID int64
	Detail                 string
}

// openVoiceJoinsSQL takes the newest voice_joined or voice_left of everybody
// in every channel, and keeps an agent's voice_joined (VoiceJoinedAtKey). With
// one MAX, SQLite takes the other columns from the row that has it. No index
// finds these rows, so the walk is along the primary key and ?1 rows long at
// the most: ids are given in order and no row is ever deleted.
const openVoiceJoinsSQL = `SELECT actor, subject, detail FROM (
	SELECT MAX(id) AS newest, actor, subject, action, detail FROM audit_events
	WHERE id > (SELECT COALESCE(MAX(id), 0) FROM audit_events) - ?1 AND action IN (?2, ?3)
	GROUP BY actor, subject)
	WHERE action = ?2 AND instr(detail, ?4) > 0
	ORDER BY newest`

// OpenVoiceJoins is every OpenVoiceJoin among the newest within rows of the
// audit log, in the order they were written. One further back than that is not
// found.
func (s *Store) OpenVoiceJoins(ctx context.Context, within int64) ([]OpenVoiceJoin, error) {
	rows, err := s.db.QueryContext(ctx, openVoiceJoinsSQL, within, AuditVoiceJoined, AuditVoiceLeft, VoiceJoinedAtKey)
	if err != nil {
		return nil, fmt.Errorf("store: read the agents the audit log has in voice: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []OpenVoiceJoin
	for rows.Next() {
		var actor, subject, detail string
		if err := rows.Scan(&actor, &subject, &detail); err != nil {
			return nil, fmt.Errorf("store: read the agents the audit log has in voice: %w", err)
		}
		principal, ok := auditActorPrincipal(actor)
		channel, err := strconv.ParseInt(strings.TrimPrefix(subject, "channel:"), 10, 64)
		if !ok || err != nil {
			continue // no row the server wrote for a channel
		}
		out = append(out, OpenVoiceJoin{PrincipalID: principal, ChannelID: channel, Detail: detail})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the agents the audit log has in voice: %w", err)
	}
	return out, nil
}
