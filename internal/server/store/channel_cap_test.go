package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The lifetime channel cap (Permissions V2 B6, issue #3157): channels a
// member without manage_channels creates over their lifetime, archived and
// deleted ones included, bounded by channels_per_member; and its upgrade
// (D-B6-1): a database with history has no cap, a new one reads 10.

// createAsAlice is one channel creation by alice, a day after the last, so
// channels_per_day never answers first.
func (f *inviteFixture) createAsAlice(n int) (Channel, error) {
	f.t.Helper()
	return f.s.CreateChannelV1(f.ctx, ChannelCreate{CallerID: f.alice.ID, Name: fmt.Sprintf("cap-%d", n),
		Visibility: schema.ChannelPublic, Attempts: 1000}, f.now.Add(time.Duration(n)*25*time.Hour))
}

// recordNoCap writes D-B6-1's record, as the upgrade of a database with
// history does (recordChannelCapNoCap).
func (f *inviteFixture) recordNoCap() {
	f.t.Helper()
	if _, err := f.s.db.ExecContext(f.ctx,
		`INSERT INTO permission_limit_no_cap (name, recorded_at) VALUES ('channels_per_member', 1)`); err != nil {
		f.t.Fatal(err)
	}
}

// TestChannelCapTable is the issue's table: the cap (absent on a new
// database, absent on an upgraded one, 0, 1, the default, the host's
// ceiling) against the channels alice already created, archived ones
// included. want is whether one more creation is allowed.
func TestChannelCapTable(t *testing.T) {
	const ceiling = 3
	for _, tt := range []struct {
		name    string
		noCap   bool  // the upgrade's "no cap" record
		stored  any   // the owner's value; nil: none
		host    Bound // the ceiling
		made    int   // channels alice created first
		archive int   // of which archived
		want    bool
		wantCap int64 // the cap the refusal names
	}{
		{name: "absent, new database, none made", made: 0, want: true},
		{name: "absent, new database, under the default", made: 9, archive: 3, want: true},
		{name: "absent, new database, at the default", made: 10, want: false, wantCap: 10},
		{name: "absent, new database, at the default with archived", made: 10, archive: 10, want: false, wantCap: 10},
		{name: "absent, upgraded database, past the default", noCap: true, made: 12, archive: 2, want: true},
		{name: "0, none made", stored: int64(0), made: 0, want: false, wantCap: 0},
		{name: "0 on an upgraded database", noCap: true, stored: int64(0), made: 0, want: false, wantCap: 0},
		{name: "1, none made", stored: int64(1), made: 0, want: true},
		{name: "1, one archived", stored: int64(1), made: 1, archive: 1, want: false, wantCap: 1},
		{name: "the default, stored, under", stored: int64(DefaultChannelsPerMember), made: 9, want: true},
		{name: "the default, stored, at", stored: int64(DefaultChannelsPerMember), made: 10, archive: 1, want: false, wantCap: 10},
		{name: "the ceiling bounds the default", host: BoundOf(ceiling), made: ceiling, want: false, wantCap: ceiling},
		{name: "the ceiling bounds a stored value above it", host: BoundOf(ceiling), stored: int64(8), made: ceiling, want: false, wantCap: ceiling},
		{name: "the ceiling bounds an upgraded database", noCap: true, host: BoundOf(ceiling), made: ceiling, archive: 1, want: false, wantCap: ceiling},
		{name: "under the ceiling", host: BoundOf(ceiling), made: ceiling - 1, want: true},
		{name: "a ceiling of 0", host: BoundOf(0), noCap: true, made: 0, want: false, wantCap: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newInviteFixture(t)
			if tt.noCap {
				f.recordNoCap()
			}
			// Made under no bound, so the history is what the row says.
			f.storeLimit(schema.LimitChannelsPerMember, int64(1000))
			for i := 0; i < tt.made; i++ {
				ch, err := f.createAsAlice(i)
				if err != nil {
					t.Fatalf("creation %d: %v", i, err)
				}
				if i < tt.archive {
					archived := true
					if _, err := f.s.ChannelSettings(f.ctx, principalActor(f.op.ID), f.op.ID, ch.ID,
						ChannelSettingsChange{Archived: &archived}, f.now); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := f.s.db.ExecContext(f.ctx, `DELETE FROM permission_limits`); err != nil {
				t.Fatal(err)
			}
			if tt.stored != nil {
				f.storeLimit(schema.LimitChannelsPerMember, tt.stored)
			}
			f.s.SetLimitCeilings(LimitCeilings{schema.LimitChannelsPerMember: tt.host})
			auditBefore := countRows(t, f.s, "audit_events")
			_, err := f.createAsAlice(tt.made)
			var capped *ChannelCapError
			switch {
			case tt.want && err != nil:
				t.Fatalf("creation past %d: %v, want it allowed", tt.made, err)
			case !tt.want && !errors.As(err, &capped):
				t.Fatalf("creation past %d: %v, want ChannelCapError", tt.made, err)
			case !tt.want:
				if capped.Cap != tt.wantCap || capped.Count != int64(tt.made) {
					t.Errorf("refusal = %+v, want cap %d and count %d", capped, tt.wantCap, tt.made)
				}
				// The refusal writes nothing itself.
				if after := countRows(t, f.s, "audit_events"); after != auditBefore {
					t.Errorf("a refused creation wrote %d audit rows", after-auditBefore)
				}
			}
		})
	}
}

// A holder of manage_channels is not bounded by the cap, and its channels
// still count if it loses the permission: the count is of channels created.
func TestChannelCapBindsByPermission(t *testing.T) {
	f := newInviteFixture(t)
	f.storeLimit(schema.LimitChannelsPerMember, int64(0))
	op := ChannelCreate{CallerID: f.op.ID, Name: "by-the-owner", Visibility: schema.ChannelPublic, Attempts: 1000}
	if _, err := f.s.CreateChannelV1(f.ctx, op, f.now); err != nil {
		t.Fatalf("an owner under a cap of 0: %v, want allowed", err)
	}
	if _, err := f.createAsAlice(0); !errors.As(err, new(*ChannelCapError)) {
		t.Fatalf("a member under a cap of 0: %v, want ChannelCapError", err)
	}
}

// The refusal is recorded as a collision is: a channel_create_refused row
// with the cap and the count (and no name), counted against the daily
// tries, so it stops writing once they are spent.
func TestChannelCapRefusalAudit(t *testing.T) {
	f := newInviteFixture(t)
	f.storeLimit(schema.LimitChannelsPerMember, int64(0))
	req := ChannelCreate{CallerID: f.alice.ID, Name: "secret-name", Visibility: schema.ChannelPublic, Attempts: 2}
	for try := 0; try < 3; try++ {
		_, err := f.s.CreateChannelV1(f.ctx, req, f.now)
		var capped *ChannelCapError
		if !errors.As(err, &capped) {
			t.Fatalf("try %d: %v, want ChannelCapError", try, err)
		}
		err = f.s.RecordChannelCapRefused(f.ctx, req, capped, f.now)
		var limited *RenameLimitedError
		switch {
		case try < 2 && err != nil:
			t.Fatalf("record try %d: %v", try, err)
		case try == 2 && !errors.As(err, &limited):
			t.Fatalf("record try %d: %v, want RenameLimitedError once the tries are spent", try, err)
		}
	}
	rows := auditRowsOf(t, f.s, AuditChannelCreateRefused)
	if len(rows) != 2 {
		t.Fatalf("%d refused rows, want 2: one per try, none past them", len(rows))
	}
	for _, r := range rows {
		if r.Actor != principalActor(f.alice.ID) || r.Detail != "reason=channel_cap_reached cap=0 count=0" || strings.Contains(r.Detail, "secret") {
			t.Errorf("row %+v, want alice's, with the cap and the count and no name", r)
		}
	}
}

// Clearing the cap on an upgraded database leaves the "no cap" record, so
// it stays uncapped (D-B6-3); on a new one it reads the default again.
func TestChannelCapClearKeepsNoCap(t *testing.T) {
	for _, noCap := range []bool{false, true} {
		t.Run(fmt.Sprintf("no cap record %v", noCap), func(t *testing.T) {
			f := newInviteFixture(t)
			if noCap {
				f.recordNoCap()
			}
			if _, err := f.putLimits(setLimit(schema.LimitChannelsPerMember, 2)); err != nil {
				t.Fatal(err)
			}
			if b, err := f.s.channelsPerMemberTx(f.ctx, f.s.db); err != nil || b != BoundOf(2) {
				t.Fatalf("set: %+v, %v; want 2", b, err)
			}
			if _, err := f.putLimits(clearLimit(schema.LimitChannelsPerMember)); err != nil {
				t.Fatal(err)
			}
			want := BoundOf(DefaultChannelsPerMember)
			if noCap {
				want = Bound{}
			}
			if b, err := f.s.channelsPerMemberTx(f.ctx, f.s.db); err != nil || b != want {
				t.Errorf("cleared: %+v, %v; want %+v", b, err, want)
			}
			if n := countRows(t, f.s, "permission_limit_no_cap"); (n == 1) != noCap {
				t.Errorf("%d no-cap records after the clear, want the record kept exactly", n)
			}
		})
	}
}

// With no host flag there is no ceiling, so any value up to the schema's
// most may be set (Workplace's 25 stays choosable); with one, a value above
// it is refused.
func TestChannelCapCeilingAtTheWrite(t *testing.T) {
	f := newInviteFixture(t)
	if _, err := f.putLimits(setLimit(schema.LimitChannelsPerMember, 25)); err != nil {
		t.Fatalf("25 with no ceiling: %v", err)
	}
	f.s.SetLimitCeilings(LimitCeilings{schema.LimitChannelsPerMember: BoundOf(20)})
	if _, err := f.putLimits(setLimit(schema.LimitChannelsPerMember, 21)); !errors.Is(err, ErrLimitAboveCeiling) {
		t.Errorf("21 over a ceiling of 20: %v, want ErrLimitAboveCeiling", err)
	}
	if b, err := f.s.channelsPerMemberTx(f.ctx, f.s.db); err != nil || b != BoundOf(20) {
		t.Errorf("a stored 25 under a ceiling of 20 reads %+v, %v; want 20", b, err)
	}
}

// The block sends no cap as absent, never as 0, with the ceiling absent
// when the host sets none.
func TestChannelCapInTheBlock(t *testing.T) {
	for _, tt := range []struct {
		name           string
		noCap          bool
		host           Bound
		def, eff, ceil *int64
	}{
		{name: "new database", def: ptr(10), eff: ptr(10)},
		{name: "upgraded database", noCap: true},
		{name: "upgraded under a ceiling", noCap: true, host: BoundOf(4), eff: ptr(4), ceil: ptr(4)},
		{name: "new under a ceiling of 0", host: BoundOf(0), def: ptr(10), eff: ptr(0), ceil: ptr(0)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newInviteFixture(t)
			if tt.noCap {
				f.recordNoCap()
			}
			f.s.SetLimitCeilings(LimitCeilings{schema.LimitChannelsPerMember: tt.host})
			block, err := f.s.PermissionLimits(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			v := channelCapEntry(t, block)
			if v.Limit != schema.LimitChannelsPerMember || v.Value != nil || !samePtr(v.Default, tt.def) || !samePtr(v.Effective, tt.eff) || !samePtr(v.Ceiling, tt.ceil) {
				t.Errorf("entry %s, want default %s, effective %s, ceiling %s", fmtLimit(v), fmtPtr(tt.def), fmtPtr(tt.eff), fmtPtr(tt.ceil))
			}
		})
	}
}

// channelCapEntry is the block's entry for the lifetime channel cap.
func channelCapEntry(t *testing.T, block []schema.PermissionLimitV1) schema.PermissionLimitV1 {
	t.Helper()
	for _, v := range block {
		if v.Limit == schema.LimitChannelsPerMember {
			return v
		}
	}
	t.Fatalf("the block has no channels_per_member: %+v", block)
	return schema.PermissionLimitV1{}
}

// A "no cap" record that cannot be read refuses the creation, and the block
// shows the cap as enforced, effective 0.
func TestChannelCapRecordUnreadable(t *testing.T) {
	f := newInviteFixture(t)
	if _, err := f.s.db.ExecContext(f.ctx, `DROP TABLE permission_limit_no_cap`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.createAsAlice(0); !errors.Is(err, ErrLimitUnreadable) {
		t.Fatalf("creation: %v, want ErrLimitUnreadable", err)
	}
	block, err := f.s.PermissionLimits(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v := channelCapEntry(t, block); !isN(v.Effective, 0) || !isN(v.Default, DefaultChannelsPerMember) {
		t.Errorf("entry %s, want effective 0 and the compiled default", fmtLimit(v))
	}
}

// TestChannelCapMigration is D-B6-1 on fixture databases at the schema
// before migration channels_per_member_no_cap: one with a member who has
// created twelve channels (two archived) gets the "no cap" record and lets
// that member create a thirteenth; one with history but no principal (a
// server setting alone) gets it too; an empty one, which this release
// creates, gets none and caps at 10. The migration writes no limit value,
// no revision and no audit row, and reopening changes nothing.
func TestChannelCapMigration(t *testing.T) {
	ctx := context.Background()
	// The migration's index: the schema before it is its position.
	at := -1
	for i, m := range namedMigrations {
		if m.name == "channels_per_member_no_cap" {
			at = i
		}
	}
	if at < 0 {
		t.Fatal("no migration channels_per_member_no_cap")
	}

	t.Run("a member who created more than 10", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "conch.db")
		f := newInviteFixtureAt(t, path)
		f.storeLimit(schema.LimitChannelsPerMember, int64(1000))
		for i := 0; i < 12; i++ {
			ch, err := f.createAsAlice(i)
			if err != nil {
				t.Fatal(err)
			}
			if i < 2 {
				archived := true
				if _, err := f.s.ChannelSettings(ctx, principalActor(f.op.ID), f.op.ID, ch.ID, ChannelSettingsChange{Archived: &archived}, f.now); err != nil {
					t.Fatal(err)
				}
			}
		}
		// The revision as it reads before the rewind (reading it after would
		// need member_profile, which the rewind drops).
		revBefore := f.s.mustRevision(t)
		// Back to the schema before the migration: no stored limit and no
		// record table, at its version.
		for _, stmt := range []string{
			`DELETE FROM permission_limits`,
			`DROP TRIGGER dm_conversations_no_update`,              // migration 98 (issue #3951); it comes back without the column
			`ALTER TABLE dm_conversations DROP COLUMN newest_file`, // migration 98
			`CREATE TRIGGER dm_conversations_no_update BEFORE UPDATE ON dm_conversations BEGIN SELECT RAISE(ABORT, 'a conversation never changes'); END`,
			`DROP TABLE invite_credentials`,                          // migration 97 (issue #3556)
			`DROP TABLE channel_voice_mutes`,                         // migration 96 (issue #3607)
			`DROP TRIGGER channels_room_stays_closed`,                // migration 95 (issue #3236)
			`DROP TRIGGER channels_room_starts_empty`,                // migration 95 (issue #3236)
			`DROP TRIGGER messages_only_body_changes`,                // migration 95; it and the three below come back with it
			`DROP TRIGGER message_removals_no_delete`,                // migration 95
			`DROP TRIGGER message_revisions_no_delete`,               // migration 95
			`DROP TRIGGER message_guest_attribution_no_delete`,       // migration 95
			`DROP INDEX messages_by_bot_trigger`,                     // migration 95
			`DROP INDEX runs_by_message`,                             // migration 95
			`DROP INDEX runs_by_bot_trigger`,                         // migration 95
			`DROP TABLE temporary_room_creations`,                    // migration 94 (issue #3233)
			`DROP TABLE temporary_room_settings`,                     // migration 94
			`ALTER TABLE channels DROP COLUMN temporary`,             // migration 94
			`ALTER TABLE channels DROP COLUMN lobby_id`,              // migration 94
			`ALTER TABLE channels DROP COLUMN room_owner_id`,         // migration 94
			`ALTER TABLE channels DROP COLUMN capacity`,              // migration 94
			`ALTER TABLE channels DROP COLUMN temporary_room_lobby`,  // migration 94
			`ALTER TABLE channels DROP COLUMN room_name_pattern`,     // migration 94
			`ALTER TABLE channels DROP COLUMN room_default_capacity`, // migration 94
			`ALTER TABLE channels DROP COLUMN room_default_access`,   // migration 94
			// And migration 93 (#3415).
			`ALTER TABLE credentials DROP COLUMN made_with`,
			`ALTER TABLE hooks DROP COLUMN made_with`,
			`ALTER TABLE sign_in_links DROP COLUMN made_with`,
			// Migration 91 (#3084) is after this one too; the passkeys table's indexes go with it.
			`DROP INDEX credentials_recent_auth_passkey`,
			`DROP INDEX credentials_minted_by_passkey`,
			`ALTER TABLE credentials DROP COLUMN recent_auth_passkey_id`,
			`ALTER TABLE credentials DROP COLUMN minted_by_passkey_id`,
			`ALTER TABLE principals DROP COLUMN passkey_enrolled_at`,
			`DROP INDEX principals_webauthn_user_handle`,
			`ALTER TABLE principals DROP COLUMN webauthn_user_handle`,
			`DROP TABLE passkeys`,
			// Migrations 87 (#3150), 88 (#3151), 89 (#3152) and 90 (#3189) are after this one too.
			`DROP TRIGGER channel_members_bot_joined`,
			`DROP TABLE channel_notices`,
			`DROP TABLE agent_owned_channels`,
			`DROP TABLE agent_scope_requests`,
			`DROP TABLE agent_grant_suspensions`,
			`DROP TABLE member_profile`, // migration 86 (issue #3159), after this one
			// Migration 85 (issue #3158) is after this one: dropped, and applied again.
			`ALTER TABLE account_notices DROP COLUMN issuer_name`,
			`ALTER TABLE account_notices DROP COLUMN member_name`,
			`ALTER TABLE account_notices DROP COLUMN channel_name`,
			`DROP TABLE permission_limit_no_cap`,
			fmt.Sprintf(`PRAGMA user_version = %d`, at),
		} {
			if _, err := f.s.db.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		wantAudit := countRows(t, f.s, "audit_events")
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		for pass := 1; pass <= 2; pass++ {
			s := openTestStoreAt(t, path)
			if n := countRows(t, s, "permission_limit_no_cap"); n != 1 {
				t.Fatalf("pass %d: %d no-cap records, want 1", pass, n)
			}
			if n := countRows(t, s, "permission_limits"); n != 0 {
				t.Errorf("pass %d: %d stored limits, want none", pass, n)
			}
			if rev := s.mustRevision(t); rev != revBefore {
				t.Errorf("pass %d: revision %d, want %d unchanged", pass, rev, revBefore)
			}
			if n := countRows(t, s, "audit_events"); n != wantAudit {
				t.Errorf("pass %d: %d audit rows, want %d: the migration writes none", pass, n, wantAudit)
			}
			if b, err := s.channelsPerMemberTx(ctx, s.db); err != nil || b.Set {
				t.Errorf("pass %d: cap %+v, %v; want no cap", pass, b, err)
			}
			_, err := s.CreateChannelV1(ctx, ChannelCreate{CallerID: f.alice.ID, Name: fmt.Sprintf("after-%d", pass),
				Visibility: schema.ChannelPublic, Attempts: 1000}, f.now.Add(time.Duration(20+pass)*25*time.Hour))
			if err != nil {
				t.Errorf("pass %d: a member with 12 channels creates another: %v, want allowed", pass, err)
			}
			wantAudit = countRows(t, s, "audit_events")
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})

	for _, tt := range []struct {
		name  string
		seed  []string
		noCap bool
	}{
		{"an empty database", nil, false},
		{"history: a server setting alone", []string{
			`INSERT INTO server_settings (key, value, updated_at) VALUES ('server_name', 'conch.example', 1)`}, true},
		{"history: an audit row alone", []string{
			`INSERT INTO audit_events (actor, action, subject, detail, created_at) VALUES ('system', 'server_started', 'server', '', 1)`}, true},
		{"history: a principal, setup still pending", []string{freezePeople}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conch.db")
			old := storeAtVersion(t, path, at)
			for _, stmt := range tt.seed {
				if _, err := old.db.Exec(stmt); err != nil {
					t.Fatalf("seed %q: %v", stmt, err)
				}
			}
			if err := old.db.Close(); err != nil {
				t.Fatal(err)
			}
			s := openTestStoreAt(t, path)
			if n := countRows(t, s, "permission_limit_no_cap"); (n == 1) != tt.noCap {
				t.Errorf("%d no-cap records, want the record %v", n, tt.noCap)
			}
			want := BoundOf(DefaultChannelsPerMember)
			if tt.noCap {
				want = Bound{}
			}
			if b, err := s.channelsPerMemberTx(ctx, s.db); err != nil || b != want {
				t.Errorf("cap %+v, %v; want %+v", b, err, want)
			}
		})
	}
}

// The migration file's literal is the schema's name for the limit.
func TestChannelCapNoCapLiteral(t *testing.T) {
	if channelCapNoCapLimit != string(schema.LimitChannelsPerMember) {
		t.Errorf("channelCapNoCapLimit = %q, want %q", channelCapNoCapLimit, schema.LimitChannelsPerMember)
	}
	if !channelCapUpgradeRecordsNoCap(true) || channelCapUpgradeRecordsNoCap(false) {
		t.Error("D-B6-1 as built: a database with history has no cap, a new one is capped")
	}
}

func ptr(n int64) *int64 { return &n }

func samePtr(a, b *int64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func fmtPtr(p *int64) string {
	if p == nil {
		return "absent"
	}
	return fmt.Sprint(*p)
}

func fmtLimit(v schema.PermissionLimitV1) string {
	return fmt.Sprintf("{%s value %s default %s effective %s ceiling %s}", v.Limit, fmtPtr(v.Value), fmtPtr(v.Default), fmtPtr(v.Effective), fmtPtr(v.Ceiling))
}
