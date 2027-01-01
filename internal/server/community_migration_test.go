package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// communityMigration is the store's migration 40 (issue #979), which this
// test runs over a database that held rows before it.
const communityMigration = 40

// Issue #979, the whole chain after migration 40 (CLAUDE.md rule 3):
// request, notify, resolve, audit, through the REST API of a server whose
// database was converted to the community model with rows in it. bob, who
// was in no channel but #belgium, was put in #general (the open channel,
// now a default channel) by the migration, without the right to decide: he
// sees the approval read-only and is refused, audited. The owner keeps the
// right it held, and its one decision resolves the approval, as the quorum
// says it should.
func TestCommunityMigrationApprovalChain(t *testing.T) {
	ctx := context.Background()
	path := newTestDBPath(t)

	// A server at 39: an owner with the right in #general, alice in it with
	// the right too, bob in #belgium only, and #general the open channel.
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	root, _, rootTok, err := st.BootstrapOperator(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) (store.Principal, string) {
		p, err := st.CreatePrincipal(ctx, store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := st.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		return p, tok
	}
	alice, aliceTok := mk("alice")
	bob, bobTok := mk("bob")
	general, err := st.CreateChannel(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	belgium, err := st.CreateChannel(ctx, "belgium")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	for _, m := range []struct {
		ch store.Channel
		p  store.Principal
	}{{general, root}, {general, alice}, {belgium, bob}} {
		if _, err := st.PutChannelMember(ctx, "system", m.ch.ID, m.p.ID, 0, &yes); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	// Migration 41 and later: extend this undo list (and its twin,
	// rewindToBeforeCommunity in internal/server/store) with your DDL in
	// reverse, or the database stays newer than 39 and migration 40 never runs.
	for _, stmt := range []string{
		// Undo migration 41's DDL (archived_at), then migration 40's: the
		// database is as a server at 39 held it.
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
		// migration 77 (issue #3100)
		"DROP TABLE permission_limits",                             // migration 81 (issue #3156)
		"ALTER TABLE invites DROP COLUMN credential_issuer",        // migration 80 (issue #3147)
		"ALTER TABLE channels DROP COLUMN visibility_ordinary",     // migration 80
		"ALTER TABLE channel_members DROP COLUMN manages_ordinary", // migration 80
		"ALTER TABLE channel_members DROP COLUMN via",              // migration 80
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
		"DROP TABLE password_recovery_codes",                 // migration 65 (issue #2266)
		"DROP INDEX account_notices_open_recovery_request",
		"ALTER TABLE account_notices DROP COLUMN recovery_request_id",
		"DROP TABLE password_recovery_requests",    // migration 64 (issue #2263)
		"ALTER TABLE credentials DROP COLUMN kept", // migration 63 (issue #2261)
		"ALTER TABLE credentials DROP COLUMN device_name",
		"ALTER TABLE credentials DROP COLUMN kept_renewal_audited_at",
		"ALTER TABLE pending_logins DROP COLUMN keep_device_name",
		"ALTER TABLE account_notices DROP COLUMN device_name",
		"ALTER TABLE server_mode DROP COLUMN keep_operator_signin",
		"DROP TABLE call_room_holders", // migration 56 (issue #2032); children before parents
		"DROP TABLE call_rooms",
		"DROP TABLE private_call_actions", // migration 55 (issue #2030)
		"DROP TABLE private_call_holders",
		"DROP TABLE private_calls",
		"DROP TABLE dm_contact_preferences",             // migration 54 (issue #2018)
		"ALTER TABLE principals DROP COLUMN dm_allowed", // migration 54
		"DROP TABLE direct_messages_fts",                // migration 53 (issue #2017); children before parents
		"DROP TABLE dm_read_marks",
		"DROP TABLE dm_files",
		"DROP TABLE direct_message_removals",
		"DROP TABLE direct_message_revisions",
		"DROP TABLE direct_messages",
		"DROP TABLE dm_viewer_state",
		"DROP TABLE dm_conversations",
		"DROP TABLE account_notices",                      // migration 52 (issue #2042)
		"ALTER TABLE credentials DROP COLUMN self_made",   // migration 52 (issue #2042)
		"ALTER TABLE sign_in_links DROP COLUMN self_made", // migration 52
		"DROP TABLE blocks",                               // migration 51 (issue #1832)
		"DROP TABLE push_registrations",                   // migration 49 (issue #1714)
		"DROP TABLE notification_preferences",             // migration 48 (issue #1713)
		"ALTER TABLE channels DROP COLUMN posting",
		"ALTER TABLE channels DROP COLUMN topic", // migration 47 (issue #1503)
		`CREATE TABLE open_channels (channel_id INTEGER PRIMARY KEY REFERENCES channels (id), added_by INTEGER REFERENCES principals (id), added_at INTEGER NOT NULL)`, // migration 46 (issue #998)
		"DROP TABLE message_removals",                         // migration 45 (issue #849); its triggers go with it
		"DROP TABLE channel_bans",                             // migration 45 (issue #849)
		"DROP TABLE admin_actions",                            // migration 43 (issue #1326)
		"ALTER TABLE agent_manifests DROP COLUMN admin",       // migration 43
		"ALTER TABLE agent_manifests DROP COLUMN permissions", // migration 43
		"ALTER TABLE credentials DROP COLUMN issued_by",       // migration 42 (issue #1024)
		"ALTER TABLE hooks DROP COLUMN issued_by",             // migration 42 (issue #1024)
		"ALTER TABLE channels DROP COLUMN archived_at",
		"DROP TRIGGER channels_default_public_insert",
		"DROP TRIGGER channels_default_public_update",
		"ALTER TABLE channels DROP COLUMN visibility",
		"ALTER TABLE channels DROP COLUMN is_default",
		"ALTER TABLE channels DROP COLUMN default_listed_by",
		"DROP TABLE legacy_history_bounds",
		"ALTER TABLE invites DROP COLUMN link",
		"DELETE FROM server_settings WHERE key IN ('open_signup', 'member_link_default_expiry_seconds')",
		fmt.Sprintf("INSERT INTO open_channels (channel_id, added_by, added_at) VALUES (%d, %d, 0)", general.ID, root.ID),
		`INSERT INTO server_settings (key, value, updated_at) VALUES ('open_joining', 'account', 0)`,
		fmt.Sprintf("PRAGMA user_version = %d", communityMigration-1),
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("rewind %q: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Open it: migration 40 runs. Then serve it.
	st, err = store.Open(ctx, path)
	if err != nil {
		t.Fatalf("store.Open (migrate): %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var mu sync.Mutex
	var notified []string
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		notified = append(notified, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ntfy.Close()
	srv := New(Config{AuthMode: AuthRequired, DataDir: t.TempDir(), Listen: "127.0.0.1:0", Version: "v1.2.3-test",
		Ntfy: approvals.NtfyConfig{Server: ntfy.URL, ApprovalsTopic: "approvals", UrgentTopic: "urgent", Timeout: time.Second}}, st)
	defer srv.approvals.Close()
	testDBPaths.Store(srv, path)
	f := &authFixture{srv: srv, root: root, rootTok: rootTok, alice: alice, aliceTok: aliceTok}

	// The migration's writes: bob in #general without the right; the owner
	// and alice keep theirs.
	members, err := st.ListChannelMembers(ctx, general.ID)
	if err != nil {
		t.Fatal(err)
	}
	decides := map[int64]bool{}
	for _, m := range members {
		decides[m.PrincipalID] = m.CanDecide
	}
	if d, in := decides[bob.ID]; !in || d {
		t.Fatalf("bob in general = %v, can_decide %v; want joined without the right", in, d)
	}
	if !decides[root.ID] || !decides[alice.ID] {
		t.Fatalf("rights after the migration = %v; want the owner's and alice's kept", decides)
	}

	// Request.
	rec := f.do(t, "POST", "/v1/approvals", aliceTok, createApprovalBody(general.ID, 0))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	id := decodeBody[schema.CreateApprovalResponseV1](t, rec).Approval.ID
	path2 := fmt.Sprintf("/v1/approvals/%d/decisions", id)

	// Notify.
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(notified)
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the approval was never notified")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// bob sees it, read-only, and is refused, audited; it stays pending.
	list := decodeBody[schema.ListApprovalsResponseV1](t, f.do(t, "GET", "/v1/approvals", bobTok, ""))
	if len(list.Approvals) != 1 || list.Approvals[0].ID != id || len(list.ReadOnly) != 1 || list.ReadOnly[0] != id {
		t.Fatalf("bob's list = %+v, want the approval, read-only", list)
	}
	assertErrorBody(t, f.do(t, "POST", path2, bobTok, decisionBody(0)), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if a, err := st.ApprovalByID(ctx, id); err != nil || a.State != schema.ApprovalStatePending {
		t.Fatalf("after bob's refusal approval = %+v, %v; want pending", a, err)
	}

	// Resolve: the owner's one decision meets the quorum.
	rec = f.do(t, "POST", path2, rootTok, decisionBody(0))
	if rec.Code != http.StatusOK {
		t.Fatalf("the owner's decision = %d %s", rec.Code, rec.Body)
	}
	if resp := decodeBody[schema.CastDecisionResponseV1](t, rec); resp.State != schema.ApprovalStateResolved {
		t.Fatalf("state = %s, want resolved", resp.State)
	}

	// Audit: the migration's row, bob's refusal, then created by alice,
	// decided by the owner, resolved, in that order.
	var chain []string
	refused, migrated := false, 0
	for _, e := range f.audit(t) {
		switch {
		case e.Action == store.AuditCommunityMigrated:
			migrated++
		case e.Action == "access_denied" && e.Actor == fmt.Sprintf("principal:%d", bob.ID) && strings.Contains(e.Detail, schema.ErrorCodeDecisionNotPermitted):
			refused = true
		case e.Action == store.AuditDecisionCast && e.Actor == fmt.Sprintf("principal:%d", bob.ID):
			t.Error("bob's refused decision was cast")
		case (e.Action == store.AuditApprovalCreated || e.Action == store.AuditDecisionCast || e.Action == store.AuditApprovalResolved) &&
			e.Subject == fmt.Sprintf("approval:%d", id):
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	if migrated != 1 {
		t.Errorf("community_migrated rows = %d, want 1", migrated)
	}
	if !refused {
		t.Error("bob's refusal was not audited")
	}
	want := []string{
		store.AuditApprovalCreated + " " + fmt.Sprintf("principal:%d", alice.ID),
		store.AuditDecisionCast + " " + fmt.Sprintf("principal:%d", root.ID),
		store.AuditApprovalResolved + " system",
	}
	if strings.Join(chain, "|") != strings.Join(want, "|") {
		t.Errorf("audit chain = %q, want %q", chain, want)
	}
}
