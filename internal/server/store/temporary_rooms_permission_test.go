package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// create_temporary_rooms, the thirteenth catalog permission (Permissions V2
// B3a, issue #3230; ADR-014 amendment B6-B; D-B3-7). It is a cell and
// nothing else yet: these tests pin its defaults, its dependency on
// use_voice and the voice brake, what each profile, preset and setup choice
// writes for it, and that an upgrade changes no other answer. TestPermitted
// (permissions_test.go) covers it for every principal kind, role, brake and
// document through designDefaults and designRequires.

const tempRooms = schema.PermCreateTemporaryRooms

// storedTempRooms is the stored row of role.create_temporary_rooms: ok is
// false when there is none.
func storedTempRooms(t *testing.T, s *Store, role schema.PermissionRole) (granted, ok bool) {
	t.Helper()
	v, ok := storedCells(t, s)[permissionCell{role, tempRooms}]
	return v, ok
}

// TestTemporaryRoomsDependencyAndBrake: the member cell can't be turned on
// while use_voice is off in its column, nor use_voice turned off under it
// (the existing dependency check), and the voice brake withholds it from a
// member and an operator whose cell is on (Permitted and HeldBy alike).
func TestTemporaryRoomsDependencyAndBrake(t *testing.T) {
	voiceOff := []schema.PermissionChangeV1{member(schema.PermShareScreen, false), member(schema.PermUseCamera, false), member(schema.PermUseVoice, false)}
	for _, tt := range []struct {
		name    string
		setup   []schema.PermissionChangeV1
		changes []schema.PermissionChangeV1
		wantErr error
		perm    schema.Permission
	}{
		{name: "member cell on with member voice on", changes: []schema.PermissionChangeV1{member(tempRooms, true)}},
		{name: "member cell on with member voice off", setup: voiceOff, changes: []schema.PermissionChangeV1{member(tempRooms, true)},
			wantErr: ErrPermissionsConflict, perm: tempRooms},
		{name: "member voice off under the member cell", setup: []schema.PermissionChangeV1{member(tempRooms, true)}, changes: voiceOff,
			wantErr: ErrPermissionsConflict, perm: tempRooms},
		{name: "operator voice off under the operator default", changes: []schema.PermissionChangeV1{
			member(schema.PermShareScreen, false), member(schema.PermUseCamera, false), member(schema.PermUseVoice, false),
			operatorCell(schema.PermShareScreen, false), operatorCell(schema.PermUseCamera, false), operatorCell(schema.PermUseVoice, false)},
			wantErr: ErrPermissionsConflict, perm: tempRooms},
		{name: "operator voice off with the operator cell off too", changes: []schema.PermissionChangeV1{
			member(schema.PermShareScreen, false), member(schema.PermUseCamera, false), member(schema.PermUseVoice, false),
			operatorCell(schema.PermShareScreen, false), operatorCell(schema.PermUseCamera, false), operatorCell(tempRooms, false),
			operatorCell(schema.PermUseVoice, false)}},
		// Precedence: members never exceed operators.
		{name: "member cell on with the operator cell off", changes: []schema.PermissionChangeV1{member(tempRooms, true), operatorCell(tempRooms, false)},
			wantErr: ErrPermissionsConflict, perm: tempRooms},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPermFixture(t)
			if len(tt.setup) > 0 {
				f.ownerSets(tt.setup...)
			}
			before := f.cells()
			_, err := f.put("owner", schema.PutPermissionsRequestV1{Revision: f.revision(), Changes: tt.changes})
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("put: %v", err)
				}
				return
			}
			var pe *PermissionError
			if !errors.As(err, &pe) || !errors.Is(pe.Err, tt.wantErr) || pe.Permission != tt.perm {
				t.Fatalf("put = %v, want %v naming %s", err, tt.wantErr, tt.perm)
			}
			if got := f.cells(); !mapsEqual(got, before) {
				t.Errorf("a refused write changed the cells: %v -> %v", before, got)
			}
		})
	}

	t.Run("the voice brake withholds it", func(t *testing.T) {
		f := newPermFixture(t)
		f.ownerSets(member(tempRooms, true))
		for _, tc := range []struct {
			name string
			want bool
		}{
			{"owner", true}, {"owner-braked", true},
			{"operator-1", true}, {"operator-no-voice", false},
			{"member-1", true}, {"member-no-voice", false}, {"member-no-invite", true},
			{"agent-1", false}, {"guest-1", false}, {"member-disabled", false}, {"member-hidden", false},
		} {
			id := f.ids[tc.name]
			got, err := f.s.Permitted(f.ctx, id, tempRooms)
			if err != nil || got != tc.want {
				t.Errorf("%s holds create_temporary_rooms = %v, %v; want %v", tc.name, got, err, tc.want)
			}
			p, err := f.s.PrincipalByID(f.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			held, err := f.s.HeldBy(f.ctx, p, tempRooms, schema.PermShareScreen)
			if err != nil || len(held) != 2 || held[0] != tc.want {
				t.Errorf("%s HeldBy = %v, %v; want create_temporary_rooms %v", tc.name, held, err, tc.want)
			}
			// It goes with share_screen, which the same brake withholds.
			if err == nil && len(held) == 2 && tc.name != "agent-1" && tc.name != "guest-1" && held[0] != held[1] {
				t.Errorf("%s: create_temporary_rooms %v but share_screen %v under the same brake", tc.name, held[0], held[1])
			}
		}
	})

	t.Run("independent of channel creation", func(t *testing.T) {
		f := newPermFixture(t)
		f.ownerSets(member(schema.PermCreatePublicChannels, false), member(schema.PermCreatePrivateChannels, false), member(tempRooms, true))
		id := f.ids["member-1"]
		for perm, want := range map[schema.Permission]bool{tempRooms: true, schema.PermCreatePublicChannels: false, schema.PermCreatePrivateChannels: false} {
			if got, err := f.s.Permitted(f.ctx, id, perm); err != nil || got != want {
				t.Errorf("member-1 holds %s = %v, %v; want %v", perm, got, err, want)
			}
		}
		f.ownerSets(member(schema.PermCreatePublicChannels, true), member(schema.PermCreatePrivateChannels, true), member(tempRooms, false))
		for perm, want := range map[schema.Permission]bool{tempRooms: false, schema.PermCreatePublicChannels: true, schema.PermCreatePrivateChannels: true} {
			if got, err := f.s.Permitted(f.ctx, id, perm); err != nil || got != want {
				t.Errorf("member-1 holds %s = %v, %v; want %v", perm, got, err, want)
			}
		}
	})
}

func mapsEqual(a, b map[permissionCell]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// TestTemporaryRoomsProfiles (D-B3-7): only a profile chosen by name writes
// the member cell, an explicit row: Private off, Community and Workplace on.
// A preset (group, personal) writes no row for it and leaves it as it
// stands: off on a server that never changed it.
func TestTemporaryRoomsProfiles(t *testing.T) {
	for _, tt := range []struct {
		name    string
		start   []schema.PermissionChangeV1
		req     func(rev int64) schema.PutPermissionsRequestV1
		want    bool
		wantRow bool // an explicit member row is stored
		wantErr error
	}{
		{name: "private by name", req: profileReq(schema.ProfilePrivate), want: false, wantRow: true},
		{name: "community by name", req: profileReq(schema.ProfileCommunity), want: true, wantRow: true},
		{name: "workplace by name", req: profileReq(schema.ProfileWorkplace), want: true, wantRow: true},
		{name: "private by name after it was on", start: []schema.PermissionChangeV1{member(tempRooms, true)}, req: profileReq(schema.ProfilePrivate), want: false, wantRow: true},
		{name: "the group preset", req: preset(schema.PresetGroup), want: false},
		{name: "the personal preset", req: preset(schema.PresetPersonal), want: false},
		// A preset leaves the cell as it stands, even when an owner turned it on.
		{name: "the group preset after it was on", start: []schema.PermissionChangeV1{member(tempRooms, true)}, req: preset(schema.PresetGroup), want: true, wantRow: true},
		// Community can't give members what operators lack.
		{name: "community by name with the operator cell off", start: []schema.PermissionChangeV1{operatorCell(tempRooms, false)},
			req: profileReq(schema.ProfileCommunity), wantErr: ErrPermissionsConflict},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPermFixture(t)
			if len(tt.start) > 0 {
				f.ownerSets(tt.start...)
			}
			_, err := f.put("owner", tt.req(f.revision()))
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("put = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("put: %v", err)
			}
			if got := f.cells()[permissionCell{schema.PermissionRoleMember, tempRooms}]; got != tt.want {
				t.Errorf("member.create_temporary_rooms = %v, want %v", got, tt.want)
			}
			v, ok := storedTempRooms(t, f.s, schema.PermissionRoleMember)
			if ok != tt.wantRow || (ok && v != tt.want) {
				t.Errorf("stored member row = %v (present %v), want present %v", v, ok, tt.wantRow)
			}
			// The operator column is never a profile's.
			if !f.cells()[permissionCell{schema.PermissionRoleOperator, tempRooms}] {
				t.Error("operator.create_temporary_rooms is off; no profile or preset touches it")
			}
		})
	}
}

func profileReq(p schema.MemberProfile) func(int64) schema.PutPermissionsRequestV1 {
	return func(rev int64) schema.PutPermissionsRequestV1 {
		return schema.PutPermissionsRequestV1{Revision: rev, Profile: p}
	}
}

// TestTemporaryRoomsSetupChoice (D-B3-7): PUT /v1/permissions/setup with
// open (Community) or restricted (Private) leaves the member cell at B3's
// default, off, although open stores the Community label.
func TestTemporaryRoomsSetupChoice(t *testing.T) {
	at := time.UnixMilli(1_800_000_000_000)
	for _, choice := range []schema.SetupChoice{schema.SetupChoiceOpen, schema.SetupChoiceRestricted} {
		t.Run(string(choice), func(t *testing.T) {
			s := setupStore(t)
			ctx := context.Background()
			before, err := s.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			out, err := s.ChooseSetup(ctx, 1, schema.PermissionsSetupRequestV1{Choice: choice, Revision: before.Revision}, at)
			if err != nil {
				t.Fatalf("ChooseSetup: %v", err)
			}
			if slices.Contains(out.TurnedOn, tempRooms) {
				t.Errorf("turned on %v: the setup choice never turns create_temporary_rooms on", out.TurnedOn)
			}
			if v, ok := storedTempRooms(t, s, schema.PermissionRoleMember); !ok || v {
				t.Errorf("stored member.create_temporary_rooms = %v (present %v), want an explicit off", v, ok)
			}
			if v, ok := storedTempRooms(t, s, schema.PermissionRoleOperator); !ok || !v {
				t.Errorf("stored operator.create_temporary_rooms = %v (present %v), want an explicit on", v, ok)
			}
			if member, err := s.Permitted(ctx, 4, tempRooms); err != nil || member {
				t.Errorf("member-1 holds create_temporary_rooms = %v, %v; want false", member, err)
			}
			if op, err := s.Permitted(ctx, 2, tempRooms); err != nil || !op {
				t.Errorf("operator-1 holds create_temporary_rooms = %v, %v; want true", op, err)
			}
		})
	}
}

// TestTemporaryRoomsUpgrade: a database from before member profiles (and
// so before create_temporary_rooms) upgrades with every answer of the twelve
// earlier permissions unchanged, for every principal; the new permission
// answers its defaults (operators with voice, never a member, an agent or a
// guest); no row is stored for it; and a server whose member cells equal
// Community's (as B6 wrote them) is still labelled Community, keeping the
// cell off.
func TestTemporaryRoomsUpgrade(t *testing.T) {
	everyone := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	members := func(on ...string) string {
		var vals []string
		for _, c := range freezeB1Snapshot {
			if c.role == "member" {
				vals = append(vals, "('member', '"+c.permission+"', "+strconv.Itoa(boolInt(slices.Contains(on, c.permission)))+", 20)")
			}
		}
		return `INSERT OR REPLACE INTO role_permissions (role, permission, granted, updated_at) VALUES ` + strings.Join(vals, ", ")
	}
	voice := []string{"use_voice", "share_screen", "use_camera"}
	people := append([]string{freezePeople}, freezeAgentsAndGuest...)
	// Who holds create_temporary_rooms after the upgrade, by id: the owner,
	// and operator-1 (operator-2's voice is braked). No member, agent or
	// guest.
	wantNew := map[int64]bool{1: true, 2: true}
	for _, tt := range []struct {
		name  string
		seed  []string
		label schema.MemberProfile
	}{
		{"the defaults", people, schema.ProfileCustom},
		{"equal to Private", append(slices.Clone(people), members(voice...)), schema.ProfilePrivate},
		{"equal to Community", append(slices.Clone(people), members(append([]string{"create_public_channels", "make_member_links", "see_member_directory"}, voice...)...)), schema.ProfileCommunity},
		{"equal to Workplace", append(slices.Clone(people), members(append([]string{"create_public_channels", "create_private_channels", "see_member_directory"}, voice...)...)), schema.ProfileWorkplace},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conch.db")
			old := storeAtVersion(t, path, memberProfileMigration-1)
			for _, stmt := range tt.seed {
				if _, err := old.db.Exec(stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			before := readPermissionAnswers(t, old, everyone)
			if err := old.db.Close(); err != nil {
				t.Fatal(err)
			}
			s := openTestStoreAt(t, path)
			after := readPermissionAnswers(t, s, everyone)
			for key, was := range before.held {
				if strings.HasSuffix(key, "/"+string(tempRooms)) {
					continue
				}
				if after.held[key] != was {
					t.Errorf("%s: %v before the upgrade, %v after", key, was, after.held[key])
				}
			}
			for _, id := range everyone {
				got, err := s.Permitted(context.Background(), id, tempRooms)
				if err != nil || got != wantNew[id] {
					t.Errorf("principal %d holds create_temporary_rooms = %v, %v; want %v", id, got, err, wantNew[id])
				}
			}
			for _, role := range []schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator} {
				if v, ok := storedTempRooms(t, s, role); ok {
					t.Errorf("the upgrade stored %s.create_temporary_rooms = %v; it reads its default", role, v)
				}
			}
			rec, err := s.MemberProfile(context.Background())
			if err != nil || rec.Profile != tt.label {
				t.Errorf("label %q, %v; want %q", rec.Profile, err, tt.label)
			}
		})
	}
}

// TestTemporaryRoomsUpgradeWithVoiceOff: on a server whose owner had turned
// voice off for everyone before the upgrade, migration 92 stores operators'
// create_temporary_rooms off, so the permissions document stays valid and the
// owner can still change any permission (#3230 security review). Without the
// step the new cell read its default, on, under voice off, and every later
// write failed the dependency check. The member cell is stored off too
// (its default is already off), and nobody's answers move.
func TestTemporaryRoomsUpgradeWithVoiceOff(t *testing.T) {
	everyone := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	// The owner cut voice for everyone: an operator column with voice off
	// needs the member column off too (members can't hold what operators
	// don't).
	operatorVoiceOff := `INSERT OR REPLACE INTO role_permissions (role, permission, granted, updated_at) VALUES
		('operator', 'use_voice', 0, 20), ('operator', 'share_screen', 0, 20), ('operator', 'use_camera', 0, 20),
		('member', 'use_voice', 0, 20), ('member', 'share_screen', 0, 20), ('member', 'use_camera', 0, 20)`
	path := filepath.Join(t.TempDir(), "conch.db")
	old := storeAtVersion(t, path, temporaryRoomsVoiceMigration-1)
	for _, stmt := range append(append([]string{freezePeople}, freezeAgentsAndGuest...), operatorVoiceOff) {
		if _, err := old.db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	before := readPermissionAnswers(t, old, everyone)
	if err := old.db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTestStoreAt(t, path)
	after := readPermissionAnswers(t, s, everyone)
	for key, was := range before.held {
		if after.held[key] != was {
			t.Errorf("%s: %v before the upgrade, %v after", key, was, after.held[key])
		}
	}
	if v, ok := storedTempRooms(t, s, schema.PermissionRoleOperator); !ok || v {
		t.Errorf("operator.create_temporary_rooms stored = %v, %v; want stored off", v, ok)
	}
	if v, ok := storedTempRooms(t, s, schema.PermissionRoleMember); !ok || v {
		t.Errorf("member.create_temporary_rooms stored = %v, %v; want stored off (members' voice is stored off)", v, ok)
	}
	ctx := context.Background()
	// One change in each column, so the whole document is checked whichever
	// column a write touches.
	for _, change := range []schema.PermissionChangeV1{
		member(schema.PermSeeMemberDirectory, true),
		operatorCell(schema.PermActAsMembers, false),
	} {
		doc, err := s.Permissions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutPermissions(ctx, principalActor(1), 1, schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: []schema.PermissionChangeV1{change}}, time.Now()); err != nil {
			t.Errorf("%s.%s after the upgrade: %v; want it accepted", change.Role, change.Permission, err)
		}
	}
}
