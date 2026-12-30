package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestOpenVoiceJoins: the newest row of each agent in each channel decides, a
// person's rows are never among them, and nothing further back than asked is
// read.
func TestOpenVoiceJoins(t *testing.T) {
	const at = " joined_at=2026-12-29T14:57:18.055Z"
	type row struct{ actor, action, subject, more string }
	joined := func(p, ch int, more string) row {
		return row{fmt.Sprintf("principal:%d", p), AuditVoiceJoined, fmt.Sprintf("channel:%d", ch), more}
	}
	left := func(p, ch int) row {
		return row{fmt.Sprintf("principal:%d", p), AuditVoiceLeft, fmt.Sprintf("channel:%d", ch), ""}
	}
	other := row{"principal:7", AuditVoiceTransmitStarted, "channel:1", ""}
	for _, tt := range []struct {
		name   string
		rows   []row
		within int64
		want   []string // principal/channel and the detail's end
	}{
		{name: "an empty log", within: 10},
		{name: "joined", within: 10, rows: []row{joined(7, 1, at)}, want: []string{"7/1" + at}},
		{name: "joined and left", within: 10, rows: []row{joined(7, 1, at), left(7, 1)}},
		{name: "joined again", within: 10, rows: []row{joined(7, 1, at), left(7, 1), other, joined(7, 1, " joined_at=unknown"), other}, want: []string{"7/1 joined_at=unknown"}},
		{name: "two channels, and one left", within: 10, rows: []row{joined(7, 1, at), joined(7, 2, at+" issuer=3"), left(7, 1)}, want: []string{"7/2" + at + " issuer=3"}},
		{name: "two agents, in the order they joined", within: 10, rows: []row{joined(9, 1, at), joined(7, 1, at), left(8, 1)}, want: []string{"9/1" + at, "7/1" + at}},
		{name: "a person", within: 10, rows: []row{joined(7, 1, "")}},
		{name: "rows no poller wrote", within: 10, rows: []row{{"system", AuditVoiceJoined, "channel:1", at}, {"principal:7", AuditVoiceJoined, "voice", at}}},
		{name: "just within", within: 3, rows: []row{joined(7, 1, at), other, other}, want: []string{"7/1" + at}},
		{name: "too far back", within: 3, rows: []row{joined(7, 1, at), other, other, other}},
		{name: "the leave within and the join not", within: 2, rows: []row{joined(7, 1, at), other, left(7, 1)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := openTestStore(t)
			for _, r := range tt.rows {
				if _, err := s.AppendAuditEvent(ctx, r.actor, r.action, r.subject, "channel=1 audience=channel source=observed"+r.more); err != nil {
					t.Fatal(err)
				}
			}
			open, err := s.OpenVoiceJoins(ctx, tt.within)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, j := range open {
				got = append(got, fmt.Sprintf("%d/%d%s", j.PrincipalID, j.ChannelID, strings.TrimPrefix(j.Detail, "channel=1 audience=channel source=observed")))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("open: %q, want %q", got, tt.want)
			}
		})
	}
	t.Run("walks the end of the primary key", func(t *testing.T) {
		s := openTestStore(t)
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+openVoiceJoinsSQL, 1, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(plan, "SEARCH audit_events USING INTEGER PRIMARY KEY (rowid>?)") || slices.Contains(plan, "SCAN audit_events") {
			t.Errorf("the plan is %q", plan)
		}
	})
}
