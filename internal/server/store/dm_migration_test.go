package store

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// dmObjectNames lists the tables of the DM store.
func dmObjectNames(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT name FROM sqlite_master
		WHERE type = 'table' AND (name LIKE 'dm\_%' ESCAPE '\' OR name LIKE 'direct\_message%' ESCAPE '\')
		  AND name NOT LIKE 'direct\_messages\_fts\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	return names
}

var wantDMTables = []string{
	"direct_message_removals", "direct_message_revisions", "direct_messages", "direct_messages_fts",
	"dm_contact_preferences", "dm_conversations", "dm_files", "dm_read_marks", "dm_viewer_state",
}

// dmDropStatements removes objects added by migration 53 and later, children before parents,
// for tests that exercise migrations from a database older than version 53.
var dmDropStatements = []string{
	"DROP TABLE principal_badges",                                // migration 98 (issue #3790)
	"DROP TABLE profile_badges",                                  // migration 98 (issue #3790)
	"DROP TABLE invite_credentials",                              // migration 97 (issue #3556)
	"DROP TABLE channel_voice_mutes",                             // migration 96 (issue #3607)
	"DROP TRIGGER channels_room_stays_closed",                    // migration 95 (issue #3236)
	"DROP TRIGGER channels_room_starts_empty",                    // migration 95 (issue #3236)
	"DROP TRIGGER messages_only_body_changes",                    // migration 95; it and the three below come back with it
	"DROP TRIGGER message_removals_no_delete",                    // migration 95
	"DROP TRIGGER message_revisions_no_delete",                   // migration 95
	"DROP TRIGGER message_guest_attribution_no_delete",           // migration 95
	"DROP INDEX messages_by_bot_trigger",                         // migration 95
	"DROP INDEX runs_by_message",                                 // migration 95
	"DROP INDEX runs_by_bot_trigger",                             // migration 95
	"DROP TABLE temporary_room_creations",                        // migration 94 (issue #3233)
	"DROP TABLE temporary_room_settings",                         // migration 94
	"ALTER TABLE channels DROP COLUMN temporary",                 // migration 94
	"ALTER TABLE channels DROP COLUMN lobby_id",                  // migration 94
	"ALTER TABLE channels DROP COLUMN room_owner_id",             // migration 94
	"ALTER TABLE channels DROP COLUMN capacity",                  // migration 94
	"ALTER TABLE channels DROP COLUMN temporary_room_lobby",      // migration 94
	"ALTER TABLE channels DROP COLUMN room_name_pattern",         // migration 94
	"ALTER TABLE channels DROP COLUMN room_default_capacity",     // migration 94
	"ALTER TABLE channels DROP COLUMN room_default_access",       // migration 94
	"ALTER TABLE credentials DROP COLUMN made_with",              // migration 93 (issue #3415)
	"ALTER TABLE hooks DROP COLUMN made_with",                    // migration 93
	"ALTER TABLE sign_in_links DROP COLUMN made_with",            // migration 93
	"DROP INDEX credentials_recent_auth_passkey",                 // migration 91 (issue #3084)
	"DROP INDEX credentials_minted_by_passkey",                   // migration 91
	"ALTER TABLE credentials DROP COLUMN recent_auth_passkey_id", // migration 91
	"ALTER TABLE credentials DROP COLUMN minted_by_passkey_id",   // migration 91
	"ALTER TABLE principals DROP COLUMN passkey_enrolled_at",     // migration 91
	"DROP INDEX principals_webauthn_user_handle",                 // migration 91
	"ALTER TABLE principals DROP COLUMN webauthn_user_handle",    // migration 91
	"DROP TABLE passkeys",                                        // migration 91; its indexes go with it
	// migration 90 (issue #3189)
	"DROP TRIGGER channel_members_bot_joined",
	"DROP TABLE channel_notices",                           // its triggers and index go with it
	"DROP TABLE agent_owned_channels",                      // migration 89 (issue #3152)
	"DROP TABLE agent_scope_requests",                      // migration 88 (issue #3151)
	"DROP TABLE agent_grant_suspensions",                   // migration 87 (issue #3150)
	"DROP TABLE member_profile",                            // migration 86 (issue #3159)
	"ALTER TABLE account_notices DROP COLUMN issuer_name",  // migration 85 (issue #3158)
	"ALTER TABLE account_notices DROP COLUMN member_name",  // migration 85
	"ALTER TABLE account_notices DROP COLUMN channel_name", // migration 85
	"DROP TABLE permission_limit_no_cap",                   // migration 84 (issue #3157)
	"ALTER TABLE audit_events DROP COLUMN sponsor",         // migration 83 (issue #3149)
	"DROP TABLE agent_sponsors",                            // migration 82 (issue #3148)
	"ALTER TABLE account_notices DROP COLUMN agent_name",   // migration 82
	"DROP TABLE permission_limits",                         // migration 81 (issue #3156)
	// migration 80 (issue #3147)
	"ALTER TABLE invites DROP COLUMN credential_issuer",
	"ALTER TABLE channels DROP COLUMN visibility_ordinary",
	"ALTER TABLE channel_members DROP COLUMN manages_ordinary",
	"ALTER TABLE channel_members DROP COLUMN via",
	// migration 79 (issue #2926)
	"DROP TABLE bot_cursors",
	"DROP TRIGGER channel_members_epoch",
	"DROP TABLE channel_member_epochs",
	"DROP TABLE channel_bot_opt_ins",
	"DROP TABLE channel_bot_policies",
	"DROP INDEX runs_bot_trigger",
	"ALTER TABLE runs DROP COLUMN bot_revision",
	"ALTER TABLE runs DROP COLUMN bot_trigger_id",
	"DROP TRIGGER messages_bot_reply_fixed",
	"DROP INDEX messages_bot_reply",
	"ALTER TABLE messages DROP COLUMN bot_in_reply_to",
	"DROP TABLE bot_profiles", // migration 78 (issue #2925); its trigger goes with it
	// migration 77 (issue #3100)
	"ALTER TABLE credentials DROP COLUMN recent_auth_since",
	"ALTER TABLE hooks DROP COLUMN format",               // migration 76 (issue #3036)
	"ALTER TABLE invites DROP COLUMN request_id",         // migration 75 (issue #2949)
	"ALTER TABLE invites DROP COLUMN approved_by",        // migration 75
	"DROP TABLE member_link_requests",                    // migration 75
	"ALTER TABLE pending_logins DROP COLUMN keep_client", // migration 74 (issue #2856)
	"DROP TRIGGER translation_dm_removal",                // migration 72 (issue #2836)
	"DROP TRIGGER translation_dm_edit",                   // migration 72
	"DROP TRIGGER translation_channel_removal",           // migration 72
	"DROP TRIGGER translation_channel_edit",              // migration 72
	"DROP TABLE translation_state",                       // migration 72
	"DROP TABLE translation_preferences",                 // migration 72
	"DROP TABLE translation_cache",                       // migration 72
	"DROP TABLE translation_detections",                  // migration 72
	"DROP TABLE voice_volumes",                           // migration 71 (issue #2630)
	"DROP TABLE channel_notification_settings",           // migration 70 (issue #1831)
	"DROP TABLE setup_choice",                            // migration 69 (issue #2674)
	"DROP INDEX messages_by_author",                      // migration 68 (issue #2596)
	"DROP TABLE principal_avatars",                       // migration 68
	"DROP INDEX principals_external_ref_unique",          // migration 67 (issue #2386)
	"ALTER TABLE principals DROP COLUMN external_ref",    // migration 67
	"DROP TABLE password_recovery_codes",                 // migration 66 (issue #2266)
	"ALTER TABLE channels DROP COLUMN posting",           // migration 65 (#2427)
	"DROP INDEX account_notices_open_recovery_request",
	"ALTER TABLE account_notices DROP COLUMN recovery_request_id",
	"DROP TABLE password_recovery_requests",    // migration 64 (issue #2263)
	"ALTER TABLE credentials DROP COLUMN kept", // migration 63 (issue #2261)
	"ALTER TABLE credentials DROP COLUMN device_name",
	"ALTER TABLE credentials DROP COLUMN kept_renewal_audited_at",
	"ALTER TABLE pending_logins DROP COLUMN keep_device_name",
	"ALTER TABLE account_notices DROP COLUMN device_name",
	"ALTER TABLE server_mode DROP COLUMN keep_operator_signin",
	"DROP TABLE call_room_holders", // migration 56 (issue #2032)
	"DROP TABLE call_rooms",
	"DROP TABLE private_call_actions", // migration 55 (issue #2030)
	"DROP TABLE private_call_holders",
	"DROP TABLE private_calls",
	"DROP TABLE dm_contact_preferences",             // migration 54 (issue #2018)
	"ALTER TABLE principals DROP COLUMN dm_allowed", // migration 54
	"DROP TABLE direct_messages_fts",                // migration 53 (issue #2017)
	"DROP TABLE dm_read_marks",
	"DROP TABLE dm_files",
	"DROP TABLE direct_message_removals",
	"DROP TABLE direct_message_revisions",
	"DROP TABLE direct_messages",
	"DROP TABLE dm_viewer_state",
	"DROP TABLE dm_conversations",
}

// dropDMObjects returns a migrated database to its state before migration 53:
// remove the tables, dependent indexes, triggers and column added since then.
func dropDMObjects(t *testing.T, s *Store, version int) {
	t.Helper()
	for _, stmt := range dmDropStatements {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := s.db.Exec("PRAGMA user_version = " + strconv.Itoa(version)); err != nil {
		t.Fatal(err)
	}
}

// TestPrivateCallMigrationFollowsThePolicyMigration pins the order the
// migrations were registered in: the DM store's 53, the contact policy's
// dmPolicyMigration (54), private calls (55), and private-call media (56–57).
func TestPrivateCallMigrationFollowsThePolicyMigration(t *testing.T) {
	at := func(n int, want []string) {
		t.Helper()
		if got := migrations[n-1]; len(got) == 0 || len(want) == 0 || &got[0] != &want[0] {
			t.Errorf("migration %d is not the one registered for it", n)
		}
	}
	at(dmPolicyMigration-1, dmMigration)
	at(dmPolicyMigration, dmPolicyMigrationStatements)
	at(dmPolicyMigration+1, privateCallMigration)
	at(dmPolicyMigration+2, privateCallMediaMigration)
	at(dmPolicyMigration+3, privateCallMediaWatchMigration)
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from) // #nosec G304 -- a test database this test made
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600) // #nosec G304 -- a path in this test's temporary directory
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// dmSnapshot is what a reader sees of every DM pair and message, so a reopen
// or a restored copy can be compared whole.
func dmSnapshot(t *testing.T, s *Store, viewers ...Principal) map[int64][]DMMessage {
	t.Helper()
	ctx := context.Background()
	out := map[int64][]DMMessage{}
	for _, v := range viewers {
		convs, err := s.ListDMConversations(ctx, v.ID, schema.DMStateOpen, DMListCursor{}, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range convs {
			msgs, err := s.ListDMMessagesPage(ctx, v.ID, c.ID, MessagePage{}, 100)
			if err != nil {
				t.Fatal(err)
			}
			out[v.ID*1000+c.ID] = msgs
		}
	}
	return out
}

func TestDMMigrationRenumbersMessageIDs(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "conch.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var people [4]int64
	for i, name := range []string{"alice", "bob", "carol", "dave"} {
		p, err := s.CreatePrincipal(ctx, PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		people[i] = p.ID
	}
	// Recreate the schema a database has just before migration 58.
	dropDMObjects(t, s, 52)
	for i := 52; i < 57; i++ {
		if err := s.applyMigration(ctx, i); err != nil {
			t.Fatalf("installing migration %d in the fixture: %v", i+1, err)
		}
	}
	alice, bob, carol, dave := people[0], people[1], people[2], people[3]
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := now.UnixMilli()
	exec(`INSERT INTO dm_conversations (id, lo, hi, created_at) VALUES (41, ?, ?, ?), (42, ?, ?, ?), (43, ?, ?, ?)`,
		alice, bob, at, carol, dave, at, alice, dave, at)
	exec(`INSERT INTO dm_viewer_state (principal_id, conversation_id, state, updated_at) VALUES (?, 43, 'open', ?)`, alice, at)
	exec(`INSERT INTO direct_messages (id, conversation_id, author_id, body, created_at, edited_at, client_nonce, revision) VALUES
		(10, 41, ?, 'first', ?, NULL, 'first', 1),
		(20, 42, ?, 'removed words', ?, NULL, 'removed', 3),
		(30, 41, ?, 'edited words', ?, ?, 'edited', 4),
		(40, 42, ?, 'fourth', ?, NULL, 'fourth', 2),
		(50, 41, ?, 'last', ?, NULL, 'last', 3)`, alice, at, carol, at, alice, at, at+1, dave, at, alice, at)
	exec(`INSERT INTO direct_message_revisions (message_id, revision, body, created_at)
		VALUES (30, 1, 'original words', ?), (30, 2, 'edited words', ?)`, at, at+1)
	exec(`INSERT INTO direct_message_removals (message_id, conversation_id, removed_by, removed_at) VALUES (20, 42, ?, ?)`, carol, at+2)
	exec(`INSERT INTO dm_files (id, conversation_id, uploader_id, filename, media_type, size, sha256, created_at)
		VALUES (1, 41, ?, 'a.png', 'image/png', 1, ?, ?), (2, 42, ?, 'b.png', 'image/png', 1, ?, ?)`,
		alice, fmt.Sprintf("%064d", 1), at, dave, fmt.Sprintf("%064d", 2), at)
	exec(`UPDATE dm_files SET message_id = 30 WHERE id = 1`)
	exec(`UPDATE dm_files SET message_id = 40 WHERE id = 2`)
	exec(`INSERT INTO dm_read_marks (principal_id, conversation_id, last_read_id, updated_at)
		VALUES (?, 41, 30, ?), (?, 42, 20, ?)`, bob, at+2, carol, at+3)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	s = upgraded
	for _, tc := range []struct {
		conversation, viewer int64
		want                 []int64
	}{
		{41, bob, []int64{1, 2, 3}},
		{42, carol, []int64{1, 2}},
	} {
		rows, err := s.ListDMMessagesPage(ctx, tc.viewer, tc.conversation, MessagePage{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, m := range rows {
			ids = append(ids, m.ID)
		}
		if !slices.Equal(ids, tc.want) {
			t.Fatalf("conversation %d after upgrade has IDs %v, want %v", tc.conversation, ids, tc.want)
		}
		mark, err := s.DMReadMarkFor(ctx, tc.viewer, tc.conversation)
		if err != nil || mark.LastReadID != tc.want[len(tc.want)-2] || mark.Unread != 1 || !mark.UpdatedAt.After(now) {
			t.Errorf("conversation %d remapped read mark = %+v, %v", tc.conversation, mark, err)
		}
	}
	changes, err := s.ListDMChanges(ctx, bob, 41, 2, 10)
	if err != nil || len(changes) != 2 || changes[0].ID != 3 || changes[0].Revision != 3 ||
		changes[1].ID != 2 || changes[1].Revision != 4 || !slices.Equal(changes[1].FileIDs, []int64{1}) ||
		changes[1].Body != "edited words" || !changes[1].EditedAt.Equal(now.Add(time.Millisecond)) {
		t.Errorf("conversation 41 changes = %+v, %v", changes, err)
	}
	changes, err = s.ListDMChanges(ctx, carol, 42, 0, 10)
	if err != nil || len(changes) != 2 || changes[0].ID != 2 || !slices.Equal(changes[0].FileIDs, []int64{1}) ||
		changes[1].ID != 1 || !changes[1].Removed || changes[1].Body != schema.MessageRemovedByAuthorBody {
		t.Errorf("conversation 42 changes = %+v, %v", changes, err)
	}
	hits, err := s.SearchDMMessages(ctx, bob, 41, []string{"edited"}, 3, 5)
	if err != nil || len(hits) != 1 || hits[0].ID != 2 {
		t.Errorf("search with a local cursor = %+v, %v", hits, err)
	}
	hits, err = s.SearchDMMessages(ctx, carol, 42, []string{"removed"}, 0, 5)
	if err != nil || len(hits) != 0 {
		t.Errorf("removed words after upgrade = %+v, %v", hits, err)
	}
	msg, replayed, err := s.InsertDMMessage(ctx, DMPost{ConversationID: 41, AuthorID: alice, Body: "original words",
		ClientNonce: "edited", FileIDs: []int64{1}}, now.Add(time.Second))
	if err != nil || !replayed || msg.ID != 2 || msg.Body != "edited words" {
		t.Errorf("replaying an edited send after upgrade = %+v, %v, %v", msg, replayed, err)
	}
	edit, err := s.EditDMMessage(ctx, alice, 41, 2, "edited again", func() time.Time { return now.Add(time.Second) })
	if err != nil || !edit.Changed || edit.Message.Revision != 5 || !slices.Equal(edit.Message.FileIDs, []int64{1}) {
		t.Errorf("edit at local ID 2 in conversation 41 = %+v, %v", edit, err)
	}
	removal, err := s.RemoveDMMessage(ctx, dave, 42, 2, now.Add(time.Second))
	if err != nil || !removal.Changed || removal.Message.ID != 2 || !removal.Message.Removed || len(removal.Message.FileIDs) != 0 {
		t.Errorf("remove at local ID 2 in conversation 42 = %+v, %v", removal, err)
	}
	msg, err = s.DMMessageFor(ctx, bob, 41, 2)
	if err != nil || msg.Body != "edited again" || !slices.Equal(msg.FileIDs, []int64{1}) {
		t.Errorf("conversation 41 after removing from conversation 42 = %+v, %v", msg, err)
	}
	for _, tc := range []struct{ conversation, author, want int64 }{{41, alice, 4}, {42, carol, 3}, {43, alice, 1}} {
		msg, replayed, err := s.InsertDMMessage(ctx, DMPost{ConversationID: tc.conversation, AuthorID: tc.author,
			Body: "next", ClientNonce: "next"}, now.Add(time.Second))
		if err != nil || replayed || msg.ID != tc.want {
			t.Errorf("next send in conversation %d = %+v, %v, %v, want ID %d", tc.conversation, msg, replayed, err, tc.want)
		}
	}
}

// The migration is purely additive: a database from before it keeps its
// channels, its messages and its whispers exactly, gains the DM tables empty,
// and then holds DMs; reopening changes nothing, and a restored copy of the
// file (a backup, invalidated as conchd restore does) has the same pairs.
func TestDMMigrationUpgradeReopenAndRestore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "conch.db")
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	var people [4]Principal
	for i, name := range []string{"alice", "bob", "carol", "dave"} {
		if people[i], err = s.CreatePrincipal(ctx, PrincipalHuman, name); err != nil {
			t.Fatal(err)
		}
	}
	alice, bob, carol, dave := people[0], people[1], people[2], people[3]
	// A channel of two members (a one-on-one the old way), an open message
	// and a whisper. These are what must not move.
	ch, err := s.CreateChannel(ctx, "alice-and-bob")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Principal{alice, bob, carol} {
		if _, err := s.AddChannelMember(ctx, "system", ch.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	open, err := s.InsertMessageV1(ctx, ch.ID, alice.ID, "to the channel", nil)
	if err != nil {
		t.Fatal(err)
	}
	whisper, _, err := s.InsertScopedMessage(ctx, ScopedPost{
		ChannelID: ch.ID, AuthorID: alice.ID, Body: "just us",
		Audience: schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{bob.ID}}.Normalize(alice.ID),
	})
	if err != nil {
		t.Fatal(err)
	}
	members, err := s.ListChannelMembers(ctx, ch.ID)
	if err != nil || len(members) != 3 {
		t.Fatalf("members before = %v, %v", members, err)
	}
	read := func(s *Store, who Principal) []int64 {
		return visibleIDs(t, s, ch.ID, Reader{PrincipalID: who.ID, Scoped: true})
	}
	beforeBob, beforeCarol := read(s, bob), read(s, carol)
	wantBob := []int64{open.ID, whisper.ID}
	if !reflect.DeepEqual(beforeBob, wantBob) || !reflect.DeepEqual(beforeCarol, []int64{open.ID}) {
		t.Fatalf("seed reads: bob %v carol %v", beforeBob, beforeCarol)
	}

	// Make it a database from before migration 53, the DM store: found by
	// position, so the same rewind works as later migrations are added.
	preDM := -1
	for i, m := range migrations {
		if len(m) > 0 && &m[0] == &dmMigration[0] {
			preDM = i
		}
	}
	if preDM < 0 {
		t.Fatal("dmMigration is not in migrations")
	}
	dropDMObjects(t, s, preDM)
	if got := dmObjectNames(t, s); len(got) != 0 {
		t.Fatalf("after the drop: %v", got)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Upgrade by opening.
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("Open (upgrade): %v", err)
	}
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d, %v; want %d", version, err, len(migrations))
	}
	if got := dmObjectNames(t, s); !reflect.DeepEqual(got, wantDMTables) {
		t.Fatalf("DM tables = %v, want %v", got, wantDMTables)
	}
	for _, table := range wantDMTables {
		if table == "direct_messages_fts" {
			continue
		}
		var n int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s has %d rows after the upgrade (%v), want none", table, n, err)
		}
	}
	if got := read(s, bob); !reflect.DeepEqual(got, beforeBob) {
		t.Errorf("bob reads %v after the upgrade, want %v", got, beforeBob)
	}
	if got := read(s, carol); !reflect.DeepEqual(got, beforeCarol) {
		t.Errorf("carol reads %v after the upgrade, want %v (the whisper stays whispered)", got, beforeCarol)
	}
	if got, err := s.ListChannelMembers(ctx, ch.ID); err != nil || len(got) != 3 {
		t.Errorf("members after = %v, %v", got, err)
	}

	// The upgraded database holds DMs, and they do not touch the channel.
	step := now
	tick := func() time.Time { step = step.Add(time.Second); return step }
	ab, err := s.OpenDM(ctx, alice.ID, bob.ID, tick())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenDM(ctx, bob.ID, alice.ID, tick()); err != nil {
		t.Fatal(err)
	}
	cd, err := s.OpenDM(ctx, carol.ID, dave.ID, tick())
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range []DMPost{
		{ConversationID: ab.ID, AuthorID: alice.ID, Body: "dm one", ClientNonce: "a"},
		{ConversationID: ab.ID, AuthorID: bob.ID, Body: "dm two", ClientNonce: "b"},
		{ConversationID: cd.ID, AuthorID: carol.ID, Body: "dm three", ClientNonce: "c"},
	} {
		if _, _, err := s.InsertDMMessage(ctx, p, tick()); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if got := read(s, bob); !reflect.DeepEqual(got, beforeBob) {
		t.Errorf("a DM changed what bob reads in the channel: %v", got)
	}
	var channelMessages int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM messages").Scan(&channelMessages); err != nil || channelMessages != 2 {
		t.Errorf("messages = %d (%v), want the 2 of the channel", channelMessages, err)
	}
	want := dmSnapshot(t, s, alice, bob, carol, dave)
	if len(want) != 4 {
		t.Fatalf("snapshot = %d conversations-by-viewer, want 4", len(want))
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// A copy of the file is a backup; restoring it invalidates credentials
	// (InvalidateRestored) and nothing else of a pair or a message.
	restored := filepath.Join(t.TempDir(), "restored.db")
	copyFile(t, path, restored)

	// Reopening is a no-op: the same pairs, messages and ids.
	again, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open (reopen): %v", err)
	}
	if got := dmSnapshot(t, again, alice, bob, carol, dave); !reflect.DeepEqual(got, want) {
		t.Errorf("after a reopen:\n got %v\nwant %v", got, want)
	}
	// The same pair opened again is the same conversation.
	if c, err := again.OpenDM(ctx, bob.ID, alice.ID, tick()); err != nil || c.ID != ab.ID {
		t.Errorf("reopen then open = %+v, %v; want conversation %d", c, err, ab.ID)
	}
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}

	rs, err := Open(ctx, restored)
	if err != nil {
		t.Fatalf("Open (restored copy): %v", err)
	}
	defer func() { _ = rs.Close() }()
	if _, err := rs.InvalidateRestored(ctx, tick()); err != nil {
		t.Fatalf("InvalidateRestored: %v", err)
	}
	if got := dmSnapshot(t, rs, alice, bob, carol, dave); !reflect.DeepEqual(got, want) {
		t.Errorf("restored copy:\n got %v\nwant %v", got, want)
	}
	if c, err := rs.OpenDM(ctx, dave.ID, carol.ID, tick()); err != nil || c.ID != cd.ID {
		t.Errorf("restored copy opens = %+v, %v; want the same pair and id %d", c, err, cd.ID)
	}
	var pairs int
	if err := rs.db.QueryRow("SELECT COUNT(*) FROM dm_conversations").Scan(&pairs); err != nil || pairs != 2 {
		t.Errorf("restored pairs = %d (%v), want 2", pairs, err)
	}
	// And it still searches: the index came with the file.
	if hits, err := rs.SearchDMMessages(ctx, bob.ID, ab.ID, []string{"two"}, 0, 5); err != nil || len(hits) != 1 {
		t.Errorf("restored search = %v, %v", hits, err)
	}
}

// A migrated-from-nothing database has the DM tables too, and the trigger and
// index text of the migration is what a database in the field gets.
func TestDMMigrationFreshDatabase(t *testing.T) {
	s := openFreshTestStore(t)
	if got := dmObjectNames(t, s); !reflect.DeepEqual(got, wantDMTables) {
		t.Errorf("DM tables = %v, want %v", got, wantDMTables)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'dm_conversations'`).Scan(&n); err != nil || n < 2 {
		t.Errorf("dm_conversations has %d indexes (%v); want the unique pair index and the lookup by hi", n, err)
	}
}
