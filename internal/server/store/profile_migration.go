package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The upgrade's member-profile label (Permissions V2 B6, issue #3159;
// ADR-014 amendment B6-C, docs/design/permissions-v2/03-design.md §9 row
// B6).
//
// Like the freeze of B1 (setup_choice_migration.go), this file is held to
// one rule: it reads nothing a later binary may change. It imports nothing
// from pkg/schema and reads the catalog, its defaults and the presets from
// no code: the profiles are memberProfilesB6, the literal table of
// profiles.go, and a member cell with no stored row reads its default as B1
// froze it (freezeB1Snapshot). A source test checks both.

// memberProfileMigration is the schema version that adds member_profile and
// labels a server with history (issue #3159).
const memberProfileMigration = 86

// labelMemberProfile is the Go step of migration member_profile. On a
// database with history (A1's test, as the freeze and the channel cap's
// upgrade use it: any principal, any audit row or any server setting), it
// stores the label once: the profile whose member cells the server's member
// cells equal, or custom when they equal none. The comparison uses member
// cells only, never limits (ADR-014 amendment B6-C), so a server set up
// restricted, whose lifetime cap is not 0, can still be Private.
//
// It stores the label and nothing else: no cell, no limit, no revision, no
// audit row and no event, because no answer changes. The label is never
// recomputed afterwards. A database without history stores no label: its
// owner's setup choice stores one.
func labelMemberProfile(ctx context.Context, tx *sql.Tx) error {
	var history bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM principals) OR EXISTS (SELECT 1 FROM audit_events)
		     OR EXISTS (SELECT 1 FROM server_settings)`).Scan(&history); err != nil {
		return fmt.Errorf("read whether the database is new: %w", err)
	}
	if !history {
		return nil
	}
	member := map[string]bool{}
	for _, c := range freezeB1Snapshot {
		if c.role != "member" {
			continue
		}
		value := c.granted
		var stored int
		switch err := tx.QueryRowContext(ctx,
			`SELECT granted FROM role_permissions WHERE role = 'member' AND permission = ?`, c.permission).Scan(&stored); {
		case err == nil:
			value = stored == 1
		case errors.Is(err, sql.ErrNoRows):
		default:
			return fmt.Errorf("read member.%s: %w", c.permission, err)
		}
		member[c.permission] = value
	}
	label := profileByMemberCells(member)
	now := credentialNow().Truncate(time.Millisecond).UnixMilli()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO member_profile (id, profile, set_by, set_at) VALUES (1, ?, NULL, ?)`, label, now); err != nil {
		return fmt.Errorf("label the member profile: %w", err)
	}
	return nil
}

// profileByMemberCells is the profile of memberProfilesB6, as B6 wrote it
// (asB6), whose every member cell equals member's, or "custom". A cell the
// profile names that member lacks never matches. The cells that joined after
// B6 (cellsByNameOnly: create_temporary_rooms, issue #3230) are not
// compared: this migration ran before they existed, and the B1 snapshot it
// reads has no row for them.
func profileByMemberCells(member map[string]bool) string {
	for _, t := range memberProfilesB6 {
		match := true
		for _, c := range t.asB6().member {
			if v, ok := member[c.permission]; !ok || v != c.granted {
				match = false
				break
			}
		}
		if match {
			return t.profile
		}
	}
	return "custom"
}
