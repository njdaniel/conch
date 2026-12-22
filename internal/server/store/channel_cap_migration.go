package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The upgrade of the lifetime channel cap (Permissions V2 B6, issue #3157;
// ADR-014 amendment D-B6-1, docs/design/permissions-v2/03-design.md §3.3).
//
// channels_per_member is new: before it, a member could create any number
// of channels over time, bounded only by the day. Its default of
// DefaultChannelsPerMember would refuse, after an upgrade, a member of an
// existing server who had already created more. So the upgrade decides once,
// here, and nowhere else: a database that has history when this migration
// runs on it is recorded as having no cap, and one without history (a
// database this release creates) records nothing and reads the default. The
// cap's read function (channelsPerMemberTx, limits.go) never reads
// setup_choice; it reads this record (channelCapNoCapTx).
//
// D-B6-1 is still open with Nick. The rule above is the issue's
// recommendation as ADR-014's amendment states it. The choice lives in
// channelCapUpgradeRecordsNoCap alone, so the other answer (every server
// capped at the default) is that one function returning false, and no other
// change.
//
// Like the freeze of B1 (setup_choice_migration.go), this file imports
// nothing from pkg/schema: the limit's name is a literal, which a test pins
// against schema.LimitChannelsPerMember.

// channelCapNoCapLimit is schema.LimitChannelsPerMember, written out here.
const channelCapNoCapLimit = "channels_per_member"

// channelCapNoCapStatements create the "no cap" record (D-B6-1): one row
// per limit that has no cap on this database, and only channels_per_member
// may. "No cap" is this row, never a stored 0 (0 is none allowed) and never
// a missing row (that reads the default). Clearing the limit's stored value
// leaves the row (D-B6-3); nothing deletes it.
var channelCapNoCapStatements = []string{
	`CREATE TABLE permission_limit_no_cap (
	name        TEXT    PRIMARY KEY CHECK (name = 'channels_per_member'),
	recorded_at INTEGER NOT NULL
)`,
}

// channelCapUpgradeRecordsNoCap is D-B6-1, decided for one database at its
// upgrade: whether it gets the "no cap" record, given whether it has
// history. Every database with history has no cap unless a writer sets one
// (whatever its setup choice, pending included), and a new one is capped at
// the default. This is the one place the choice is made.
func channelCapUpgradeRecordsNoCap(history bool) bool {
	return history
}

// recordChannelCapNoCap is the Go step of migration
// channels_per_member_no_cap. History is A1's test, as the freeze of B1
// uses it (freezePermissions): any principal, any audit row or any server
// setting. Where channelCapUpgradeRecordsNoCap says so, it writes the "no
// cap" record, and nothing else: no limit value, no revision and no audit
// row, since no answer changes (ADR-014 amendment B6-C, B6-F).
func recordChannelCapNoCap(ctx context.Context, tx *sql.Tx) error {
	var history bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM principals) OR EXISTS (SELECT 1 FROM audit_events)
		     OR EXISTS (SELECT 1 FROM server_settings)`).Scan(&history); err != nil {
		return fmt.Errorf("read whether the database is new: %w", err)
	}
	if !channelCapUpgradeRecordsNoCap(history) {
		return nil
	}
	now := credentialNow().Truncate(time.Millisecond).UnixMilli()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO permission_limit_no_cap (name, recorded_at) VALUES (?, ?)`, channelCapNoCapLimit, now); err != nil {
		return fmt.Errorf("record no lifetime channel cap: %w", err)
	}
	return nil
}
