package store

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// memberColumn is the permissions members hold in doc, in catalog order.
func memberColumn(doc PermissionsDocument) []schema.Permission {
	out := []schema.Permission{}
	for _, r := range doc.Rows {
		if r.Member {
			out = append(out, r.Permission)
		}
	}
	return out
}

// TestPresetsStateWhatTheyWrite (issue #3466): for every preset, on a new
// server and on upgraded ones, the member column the document says the
// preset leaves is the column applying it leaves; the document then names
// that preset, and says applying it again would change nothing; and one
// cell changed by hand matches none. A cell a preset does not write
// (create_temporary_rooms, D-B3-7) stands as it was, is stated so, and never
// stops the match.
func TestPresetsStateWhatTheyWrite(t *testing.T) {
	ctx := context.Background()
	apply := func(t *testing.T, s *Store, req schema.PutPermissionsRequestV1) PermissionsDocument {
		t.Helper()
		doc, err := s.Permissions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		req.Revision = doc.Revision
		w, err := s.PutPermissions(ctx, principalActor(1), 1, req, time.Now())
		if err != nil {
			t.Fatalf("PutPermissions(%+v) = %v", req, err)
		}
		return w.Document
	}
	newServer := func(t *testing.T) *Store { return newPermFixture(t).s }
	// An upgraded server is one from before member profiles, with history
	// and the member cells given.
	upgraded := func(cells ...string) func(*testing.T) *Store {
		return func(t *testing.T) *Store {
			path := filepath.Join(t.TempDir(), "conch.db")
			old := storeAtVersion(t, path, memberProfileMigration-1)
			for _, stmt := range append([]string{freezePeople}, cells...) {
				if _, err := old.db.Exec(stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			if err := old.db.Close(); err != nil {
				t.Fatal(err)
			}
			return openTestStoreAt(t, path)
		}
	}
	oldPersonal := `INSERT OR REPLACE INTO role_permissions (role, permission, granted, updated_at) VALUES
		('member', 'create_public_channels', 0, 20), ('member', 'create_private_channels', 0, 20),
		('member', 'make_member_links', 0, 20), ('member', 'see_member_directory', 0, 20)`

	for _, tt := range []struct {
		name  string
		open  func(*testing.T) *Store
		start []schema.PermissionChangeV1
		// before is the preset the server is said to have at the start.
		before schema.PermissionPreset
	}{
		{name: "a new server", open: newServer},
		{name: "a new server with temporary rooms on", open: newServer, start: []schema.PermissionChangeV1{member(schema.PermCreateTemporaryRooms, true)}},
		// What the group preset was until alpha.33: the defaults, private
		// channels included.
		{name: "upgraded from the old group preset", open: upgraded()},
		{name: "upgraded from the old personal preset", open: upgraded(oldPersonal), before: schema.PresetPersonal},
		{name: "upgraded, with temporary rooms on", open: upgraded(), start: []schema.PermissionChangeV1{member(schema.PermCreateTemporaryRooms, true)}},
	} {
		for _, name := range schema.Vocabularies["PermissionPreset"] {
			pr := schema.PermissionPreset(name)
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				s := tt.open(t)
				if tt.start != nil {
					apply(t, s, schema.PutPermissionsRequestV1{Changes: tt.start})
				}
				doc, err := s.Permissions(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if doc.Preset != tt.before {
					t.Errorf("before: preset %q, want %q", doc.Preset, tt.before)
				}
				stated := func(doc PermissionsDocument) []schema.Permission {
					i := slices.IndexFunc(doc.Presets, func(p schema.PermissionPresetV1) bool { return p.Preset == pr })
					if i < 0 {
						t.Fatalf("presets %+v lack %s", doc.Presets, pr)
					}
					return doc.Presets[i].Member
				}
				said := stated(doc)
				want := slices.Clone(designPresets[pr])
				if tt.start != nil {
					want = append(want, schema.PermCreateTemporaryRooms)
				}
				if !slices.Equal(said, want) {
					t.Errorf("before: %s is said to leave members %v, want %v", pr, said, want)
				}

				after := apply(t, s, schema.PutPermissionsRequestV1{Preset: pr})
				if got := memberColumn(after); !slices.Equal(got, said) {
					t.Errorf("%s left members %v, the document said %v", pr, got, said)
				}
				if after.Preset != pr {
					t.Errorf("after %s the document names %q", pr, after.Preset)
				}
				if again := stated(after); !slices.Equal(again, memberColumn(after)) {
					t.Errorf("after %s, applying it again is said to leave %v, not %v", pr, again, memberColumn(after))
				}
				// The operator holds the camera, so its member cell can go
				// off alone on every server here.
				if by := apply(t, s, schema.PutPermissionsRequestV1{Changes: []schema.PermissionChangeV1{member(schema.PermUseCamera, false)}}); by.Preset != "" {
					t.Errorf("after one cell was changed by hand the document names %q, want none", by.Preset)
				}
			})
		}
	}
}
