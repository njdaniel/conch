package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// temporaryRoomStorage is the number of migration temporary_room_storage.
func temporaryRoomStorage(t *testing.T) int {
	t.Helper()
	for i, m := range namedMigrations {
		if m.name == "temporary_room_storage" {
			return i + 1
		}
	}
	t.Fatal("no migration temporary_room_storage")
	return 0
}

// TestTemporaryRoomStorageMigration (issue #3233): a database with data in it
// at the version before upgrades with every permission answer, every limit
// it had and every channel as they were; the feature is off, no channel is a
// lobby or a room, and the four new limits read their defaults with nothing
// stored. A new database reads the same.
func TestTemporaryRoomStorageMigration(t *testing.T) {
	everyone := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	const oldColumns = "id || '', name || '|' || created_at || '|' || visibility || '|' || is_default || '|' || COALESCE(archived_at, '') || '|' || topic || '|' || posting"
	path := filepath.Join(t.TempDir(), "conch.db")
	old := storeAtVersion(t, path, temporaryRoomStorage(t)-1)
	for _, stmt := range append(append([]string{freezePeople}, freezeAgentsAndGuest...),
		`INSERT INTO channels (id, name, created_at, visibility, name_key, name_skel) VALUES (901, 'square', 10, 'public', 'square', 'square'), (902, 'den', 11, 'private', 'den', 'den'), (903, 'attic', 12, 'public', 'attic', 'attic')`,
		`UPDATE channels SET archived_at = 20 WHERE id = 903`,
		`UPDATE channels SET topic = 'hello', posting = 'managers' WHERE id = 901`,
		`INSERT INTO permission_limits (name, value, set_by, set_at) VALUES ('channels_per_day', 3, 'system', 0)`,
	) {
		if _, err := old.db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	before := readPermissionAnswers(t, old, everyone)
	channels := tableDump(t, old, "SELECT "+oldColumns+" FROM channels ORDER BY id")
	limits, err := old.PermissionLimits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	audit := countRows(t, old, "audit_events")
	if err := old.db.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded := openTestStoreAt(t, path)
	if after := readPermissionAnswers(t, upgraded, everyone); !reflect.DeepEqual(after, before) {
		t.Errorf("the upgrade changed a permission answer:\nbefore %+v\nafter  %+v", before, after)
	}
	if got := tableDump(t, upgraded, "SELECT "+oldColumns+" FROM channels ORDER BY id"); got != channels || !strings.Contains(got, "square") {
		t.Errorf("channels after the upgrade:\n%s\nbefore:\n%s", got, channels)
	}
	if got, err := upgraded.PermissionLimits(t.Context()); err != nil || !reflect.DeepEqual(got, limits) {
		t.Errorf("limits after the upgrade = %+v, %v; want %+v", got, err, limits)
	}
	if n := countRows(t, upgraded, "audit_events"); n != audit {
		t.Errorf("the upgrade wrote %d audit rows", n-audit)
	}
	for name, s := range map[string]*Store{"upgraded": upgraded, "new": openFreshTestStore(t)} {
		if got, err := s.TemporaryRoomSettings(t.Context()); err != nil || got != (schema.TemporaryRoomSettingsV1{GraceSeconds: 60}) {
			t.Errorf("%s: settings = %+v, %v; want off with 60 seconds", name, got, err)
		}
		var marked int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM channels WHERE temporary IS NOT NULL OR lobby_id IS NOT NULL OR room_owner_id IS NOT NULL OR capacity IS NOT NULL
			OR temporary_room_lobby <> 0 OR room_name_pattern IS NOT NULL OR room_default_capacity IS NOT NULL OR room_default_access IS NOT NULL`).Scan(&marked); err != nil || marked != 0 {
			t.Errorf("%s: %d channels carry temporary-room state, %v; want none", name, marked, err)
		}
		if n := countRows(t, s, "temporary_room_creations"); n != 0 {
			t.Errorf("%s: %d creations counted, want 0", name, n)
		}
		block, err := s.PermissionLimits(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, v := range block {
			if def, ok := roomDefaults[v.Limit]; ok {
				seen++
				if v.Value != nil || !isN(v.Default, def) || !isN(v.Effective, def) || !isN(v.Ceiling, def) {
					t.Errorf("%s: %s = %+v, want no value and %d", name, v.Limit, v, def)
				}
			}
		}
		if seen != len(roomDefaults) {
			t.Errorf("%s: the block has %d temporary-room limits, want %d", name, seen, len(roomDefaults))
		}
	}
	// The columns refuse what no code should write.
	for _, stmt := range []string{
		`INSERT INTO temporary_room_settings (id, enabled, grace_seconds) VALUES (2, 1, 60)`,
		`UPDATE temporary_room_settings SET grace_seconds = 601`,
		`UPDATE temporary_room_settings SET enabled = 2`,
		`UPDATE channels SET temporary = 2`,
		`UPDATE channels SET capacity = 0`,
		`UPDATE channels SET room_default_access = 'public'`,
	} {
		if _, err := upgraded.db.Exec(stmt); err == nil {
			t.Errorf("%s: accepted, want a CHECK to refuse it", stmt)
		}
	}
}

// TestPutTemporaryRoomSettingsPermission: the store asks
// change_server_settings itself, for whoever the actor is, and nobody (id 0)
// holds it; a missing row is an error, never "on".
func TestPutTemporaryRoomSettingsPermission(t *testing.T) {
	f := newInviteFixture(t)
	yes, over := true, int64(schema.MaxTemporaryRoomGraceSeconds+1)
	for _, tt := range []struct {
		name    string
		actorID int64
		req     schema.PutTemporaryRoomSettingsRequestV1
		denied  bool
		wantErr bool
	}{
		{"nobody", 0, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &yes}, true, true},
		{"a member", f.alice.ID, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &yes}, true, true},
		{"the owner, above the ceiling", f.op.ID, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &yes, GraceSeconds: &over}, false, true},
		{"the owner", f.op.ID, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &yes}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := f.s.PutTemporaryRoomSettings(f.ctx, principalActor(tt.actorID), tt.actorID, tt.req, f.now)
			if (err != nil) != tt.wantErr || errors.Is(err, ErrPermissionDenied) != tt.denied {
				t.Errorf("put = %v, want an error %v, denied %v", err, tt.wantErr, tt.denied)
			}
			if got, err := f.s.TemporaryRoomSettings(f.ctx); err != nil || got.Enabled == tt.wantErr {
				t.Errorf("stored %+v, %v; want enabled %v", got, err, !tt.wantErr)
			}
		})
	}
	if _, err := f.s.db.ExecContext(f.ctx, `DELETE FROM temporary_room_settings`); err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.TemporaryRoomSettings(f.ctx); err == nil || got.Enabled {
		t.Errorf("with no row, settings = %+v, %v; want an error and off", got, err)
	}
}

// TestLobbyMarkingStates is the store's rule by the channel's own state,
// including the one no route can make yet, a temporary room.
func TestLobbyMarkingStates(t *testing.T) {
	yes, eight := true, int64(8)
	for _, tt := range []struct {
		name  string
		state string // sets the channel's columns
		req   ChannelSettingsChange
		want  error
	}{
		{"public", `UPDATE channels SET visibility = 'public' WHERE id = ?`, ChannelSettingsChange{TemporaryRoomLobby: &yes}, nil},
		{"private", `UPDATE channels SET visibility = 'private' WHERE id = ?`, ChannelSettingsChange{TemporaryRoomLobby: &yes}, ErrTemporaryRoomNotAllowed},
		{"archived", `UPDATE channels SET visibility = 'public', archived_at = 5 WHERE id = ?`, ChannelSettingsChange{TemporaryRoomLobby: &yes}, ErrTemporaryRoomNotAllowed},
		{"temporary", `UPDATE channels SET visibility = 'public', temporary = 1 WHERE id = ?`, ChannelSettingsChange{TemporaryRoomLobby: &yes}, ErrTemporaryRoomNotAllowed},
		{"an ordinary channel written as such", `UPDATE channels SET visibility = 'public', temporary = 0 WHERE id = ?`, ChannelSettingsChange{TemporaryRoomLobby: &yes}, nil},
		{"template with an unreadable limit", `UPDATE channels SET visibility = 'public', temporary_room_lobby = 1 WHERE id = ?`,
			ChannelSettingsChange{TemporaryRoomTemplate: &schema.TemporaryRoomTemplateV1{DefaultCapacity: &eight}}, ErrLimitUnreadable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newInviteFixture(t)
			if tt.want != nil && errors.Is(tt.want, ErrLimitUnreadable) {
				f.storeLimit(schema.LimitTemporaryRoomMaxCapacity, "lots")
			}
			ch, err := f.s.CreateChannel(f.ctx, "rooms")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.db.ExecContext(f.ctx, tt.state, ch.ID); err != nil {
				t.Fatal(err)
			}
			before, err := f.s.ChannelByID(f.ctx, ch.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.s.ChannelSettings(f.ctx, principalActor(f.op.ID), f.op.ID, ch.ID, tt.req, f.now)
			if !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
				t.Fatalf("settings = %v, want %v", err, tt.want)
			}
			after, err := f.s.ChannelByID(f.ctx, ch.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tt.want != nil && !reflect.DeepEqual(after, before) {
				t.Errorf("a refused change wrote %+v -> %+v", before, after)
			}
			if tt.want == nil && !after.TemporaryRoomLobby {
				t.Error("the lobby mark was not stored")
			}
		})
	}
}

// TestChannelReadsCarryRoomFields: every way the store reads a channel reads
// the temporary-room columns, so none answers a room as an ordinary channel.
func TestChannelReadsCarryRoomFields(t *testing.T) {
	f := newInviteFixture(t)
	if _, err := f.s.PutChannelMember(f.ctx, "system", f.general.ID, f.alice.ID, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(f.ctx, `UPDATE channels SET visibility = 'public', temporary = 1, lobby_id = ?, room_owner_id = ?, capacity = 4 WHERE id = ?`,
		f.lobby.ID, f.bob.ID, f.general.ID); err != nil {
		t.Fatal(err)
	}
	check := func(how string, ch Channel, err error) {
		t.Helper()
		if err != nil || !ch.Temporary || ch.LobbyID != f.lobby.ID || ch.RoomOwnerID != f.bob.ID || ch.Capacity != 4 || ch.TemporaryRoomLobby || ch.TemporaryRoomTemplate != nil {
			t.Errorf("%s = %+v, %v; want the room's fields", how, ch, err)
		}
	}
	ch, err := f.s.ChannelByID(f.ctx, f.general.ID)
	check("by id", ch, err)
	ch, err = f.s.ChannelByName(f.ctx, "general")
	check("by name", ch, err)
	all, err := f.s.ListChannels(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	mine, err := f.s.ListChannelsForPrincipal(f.ctx, f.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	lists := map[string][]Channel{"the list": all, "the member's list": mine}
	for name, everything := range map[string]bool{"the directory": false, "the whole directory": true} {
		listing, err := f.s.ChannelDirectory(f.ctx, f.alice.ID, everything)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range listing {
			lists[name] = append(lists[name], l.Channel)
		}
	}
	for name, list := range lists {
		i := slices.IndexFunc(list, func(c Channel) bool { return c.ID == f.general.ID })
		if i < 0 {
			t.Errorf("%s has no channel general", name)
			continue
		}
		check(name, list[i], nil)
	}
}

// TestLobbyPatternIsOneAuditField: whatever a template's name pattern holds,
// the change's audit detail is one field for each change to a reader that
// splits on spaces, no part of the pattern reads as another setting, and the
// pattern can be read back.
func TestLobbyPatternIsOneAuditField(t *testing.T) {
	yes := true
	for _, pattern := range []string{
		"plain", "{owner}'s room", "x visibility=public->private y", " led and trailed ", `a " visibility=x->y`,
		"tab\tvisibility=x", "line\nvisibility=x", "wide\u2003visibility=x", "fixed\u00a0visibility=x", "next\u0085visibility=x", `\x20 visibility=x`,
	} {
		t.Run(pattern, func(t *testing.T) {
			f := newInviteFixture(t)
			ch, err := f.s.CreateChannel(f.ctx, "rooms")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.db.ExecContext(f.ctx, `UPDATE channels SET visibility = 'public' WHERE id = ?`, ch.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.ChannelSettings(f.ctx, principalActor(f.op.ID), f.op.ID, ch.ID,
				ChannelSettingsChange{TemporaryRoomLobby: &yes, TemporaryRoomTemplate: &schema.TemporaryRoomTemplateV1{NamePattern: pattern}}, f.now); err != nil {
				t.Fatal(err)
			}
			var detail string
			if err := f.s.db.QueryRowContext(f.ctx, `SELECT detail FROM audit_events WHERE action = ? ORDER BY id DESC LIMIT 1`, AuditChannelSettingsChanged).Scan(&detail); err != nil {
				t.Fatal(err)
			}
			if settingsChangedVisibility(detail) {
				t.Errorf("%s reads as a change of visibility", detail)
			}
			fields := strings.Fields(detail)
			if len(fields) != 2 || fields[0] != "temporary_room_lobby=false->true" {
				t.Fatalf("%s is %d fields, want 2", detail, len(fields))
			}
			quoted, ok := strings.CutPrefix(fields[1], `temporary_room_template.name_pattern=""->`)
			if got, err := strconv.Unquote(quoted); !ok || err != nil || got != pattern {
				t.Errorf("%s reads back as %q, %v; want %q", fields[1], got, err, pattern)
			}
		})
	}
}

// channelStateUpdate finds a statement that writes a channel's visibility or
// archive time.
var channelStateUpdate = regexp.MustCompile("(?i)UPDATE\\s+channels\\s+SET\\s[^\"`]*?\\b(visibility|archived_at)\\s*=")

// TestChannelStateWriters names every function that writes a channel's
// visibility or archive time. An archived or private channel is no lobby, so
// a new writer that can make one must clear the mark and its template with
// it, as ChannelSettings does (lobbyChangeTx), and be tested for that before
// it is added here.
func TestChannelStateWriters(t *testing.T) {
	want := map[string]int{
		"queries.go ChannelSettings":       2, // clears the mark
		"community.go setDefaultChannelTx": 1, // public only; refuses an archived channel
		"members.go createChannel":         1, // a new channel, never a lobby
		"members.go CreateChannelV1":       1, // a new channel, never a lobby
		"community.go migrateToCommunity":  1, // migration 40, before lobbies existed
		// The new room itself, which is no lobby (issue #3234).
		"temporary_rooms.go CreateTemporaryRoom": 1,
		// A live room, which is never a lobby (issue #3235).
		"temporary_room_access.go switchRoomAccessTx": 1,
		// A temporary room, which is never a lobby (issue #3236).
		"temporary_room_lifecycle.go closeTemporaryRoomTx": 1,
	}
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?(\w+)`)
	got := map[string]int{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path) //nolint:gosec // G304: a path the walk of this module found
			if err != nil {
				return err
			}
			for _, loc := range channelStateUpdate.FindAllIndex(src, -1) {
				in := "?"
				if all := name.FindAllSubmatch(src[:loc[0]], -1); len(all) > 0 {
					in = string(all[len(all)-1][1])
				}
				got[filepath.Base(path)+" "+in]++
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("writers of a channel's visibility or archive time:\n got %v\nwant %v", got, want)
	}
}
