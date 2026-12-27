package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestAgentCreationsCountAgainstDailyLimits (issue #3421, ADR-010 D-B5-1):
// an agent's creations count against channels_per_day and against the tries
// a day, as a member's do, with and without a lifetime cap (an upgraded
// server has none, so there the daily bound is the only one). Each row is
// run for a member, the reference, and for the agent.
func TestAgentCreationsCountAgainstDailyLimits(t *testing.T) {
	ctx := context.Background()
	creators := []struct {
		name string
		id   func(t *testing.T, f *ownedFixture) int64
		// marks is what the creation row says after the visibility.
		marks string
	}{
		{"a member", func(t *testing.T, f *ownedFixture) int64 {
			t.Helper()
			p, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "mia")
			mustDo(t, err)
			return p.ID
		}, " limited=1"},
		{"an agent", func(_ *testing.T, f *ownedFixture) int64 { return f.bot.ID }, " agent_owned=1 limited=1"},
	}
	tests := []struct {
		name             string
		perDay, attempts int
		// refused is how many refused tries are recorded after the first
		// creation; allowed how many creations pass before the bound.
		refused, allowed int
	}{
		{name: "channels_per_day of 1", perDay: 1, attempts: 30, allowed: 1},
		{name: "channels_per_day of 3", perDay: 3, attempts: 30, allowed: 3},
		{name: "the tries a day, creations alone", perDay: 10, attempts: 2, allowed: 2},
		{name: "the tries a day, creations and refusals", perDay: 10, attempts: 4, refused: 2, allowed: 2},
	}
	for _, tt := range tests {
		for _, lifetimeCap := range []bool{false, true} {
			for _, c := range creators {
				t.Run(fmt.Sprintf("%s/lifetime cap=%t/%s", tt.name, lifetimeCap, c.name), func(t *testing.T) {
					f := newOwnedFixture(t)
					id := c.id(t, f)
					limits := []schema.PermissionLimitChangeV1{setLimit(schema.LimitChannelsPerDay, int64(tt.perDay))}
					if lifetimeCap {
						limits = append(limits, setLimit(schema.LimitChannelsPerMember, 9))
					} else {
						_, err := f.s.db.Exec(`INSERT INTO permission_limit_no_cap (name, recorded_at) VALUES ('channels_per_member', 1)`)
						mustDo(t, err)
					}
					doc, err := f.s.Permissions(ctx)
					mustDo(t, err)
					_, err = f.s.PutPermissions(ctx, f.ownerA, f.owner.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision, Limits: limits}, time.Now())
					mustDo(t, err)

					start := time.Now().Truncate(time.Millisecond)
					create := func(n int, at time.Time) (Channel, error) {
						return f.s.CreateChannelV1(ctx, ChannelCreate{CallerID: id, Name: fmt.Sprintf("daily-%d", n),
							Visibility: schema.ChannelPublic, Attempts: tt.attempts}, at)
					}
					for i := range tt.allowed {
						ch, err := create(i, start.Add(time.Duration(i)*time.Minute))
						if err != nil {
							t.Fatalf("creation %d of %d: %v", i+1, tt.allowed, err)
						}
						var detail string
						mustDo(t, f.s.db.QueryRow("SELECT detail FROM audit_events WHERE action = ? AND subject = ?",
							AuditChannelCreated, channelSubject(ch.ID)).Scan(&detail))
						if want := fmt.Sprintf("name=%q visibility=public", ch.Name) + c.marks; detail != want {
							t.Errorf("channel_created detail = %q, want %q", detail, want)
						}
						if i > 0 {
							continue
						}
						for range tt.refused {
							mustDo(t, f.s.RecordChannelCreateRefused(ctx, ChannelCreate{CallerID: id, Name: "daily-0",
								Visibility: schema.ChannelPublic, Attempts: tt.attempts}, start))
						}
					}
					before := countRows(t, f.s, "channels")
					_, err = create(tt.allowed, start.Add(time.Hour))
					var limited *RenameLimitedError
					if !errors.As(err, &limited) {
						t.Fatalf("creation %d = %v, want RenameLimitedError", tt.allowed+1, err)
					}
					// A slot frees when the first creation leaves the window.
					if want := start.Add(RenameWindow); !limited.Until.Equal(want) {
						t.Errorf("until = %v, want %v", limited.Until, want)
					}
					if after := countRows(t, f.s, "channels"); after != before {
						t.Errorf("the refused creation made %d channels", after-before)
					}
					if _, err := create(tt.allowed, start.Add(RenameWindow+time.Second)); err != nil {
						t.Errorf("a day later = %v, want created", err)
					}
				})
			}
		}
	}
}
