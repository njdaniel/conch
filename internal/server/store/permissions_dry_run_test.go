package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The dry run's redaction rule (Permissions V2 B7a, issue #3250; ADR-013
// decision 9): a consequence names only the principals the caller may see
// now, by the member directory's rule, and counts everyone else. Every
// caller the three routes let through today is an operator or an owner, who
// sees the whole directory (see_member_directory is fixed on for operators),
// so the rule is pinned here, on the view itself, for a caller who does not.
func TestDryRunViewRedacts(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	mk := func(name string) Principal {
		t.Helper()
		p, err := s.CreatePrincipal(ctx, PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	root, _, _, err := s.BootstrapOperator(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	viewer, mate, stranger := mk("viewer"), mk("mate"), mk("stranger")
	ch, err := s.CreateChannel(ctx, "shared")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Principal{viewer, mate} {
		if _, err := s.AddChannelMember(ctx, "system", ch.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	// Members may not see the directory: a member knows only themself and
	// the people they share a channel with.
	doc, err := s.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutPermissions(ctx, principalActor(root.ID), root.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision,
		Changes: []schema.PermissionChangeV1{{Permission: schema.PermSeeMemberDirectory, Role: schema.PermissionRoleMember, Granted: false}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	ids := []int64{viewer.ID, mate.ID, stranger.ID, stranger.ID}

	for _, tt := range []struct {
		name      string
		caller    int64
		named     []string
		others    int
		wantCount int
	}{
		{"a member without the directory sees their channel-mates", viewer.ID, []string{"viewer", "mate"}, 1, 3},
		{"an owner sees everyone", root.ID, []string{"viewer", "mate", "stranger"}, 0, 3},
		{"no caller sees nobody", 0, nil, 3, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var visible map[int64]string
			err := s.withReadTx(ctx, func(tx execer) error {
				var err error
				visible, err = dryRunViewTx(ctx, tx, tt.caller)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			got := DryRunConsequences{visible: visible}.People(ids)
			var names []string
			for _, n := range got.Named {
				names = append(names, n.Name)
			}
			if !slices.Equal(names, tt.named) || got.Others != tt.others || got.Count != tt.wantCount {
				t.Errorf("People = %+v, want named %v, %d others, count %d", got, tt.named, tt.others, tt.wantCount)
			}
		})
	}
}

// A dry run commits nothing, refused or not, and a refusal is the write's
// own error.
func TestPutPermissionsDryRunRollsBack(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	root, _, _, err := s.BootstrapOperator(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	member, err := s.CreatePrincipal(ctx, PrincipalHuman, "member")
	if err != nil {
		t.Fatal(err)
	}
	count := func() (n int) {
		t.Helper()
		if err := s.db.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM audit_events) + (SELECT COUNT(*) FROM role_permissions) + (SELECT COUNT(*) FROM server_settings)").Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	off := schema.PutPermissionsRequestV1{Revision: 1, Changes: []schema.PermissionChangeV1{{Permission: schema.PermUseCamera, Role: schema.PermissionRoleMember, Granted: false}}}
	for _, tt := range []struct {
		name    string
		actorID int64
		req     schema.PutPermissionsRequestV1
		want    error
	}{
		{"accepted", root.ID, off, nil},
		{"stale", root.ID, schema.PutPermissionsRequestV1{Revision: 7, Changes: off.Changes}, ErrPermissionsStale},
		{"a member", member.ID, off, ErrPermissionDenied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := s.PutPermissionsDry(ctx, principalActor(tt.actorID), tt.actorID, tt.req, time.Now())
			if tt.want != nil {
				if !errors.Is(err, tt.want) {
					t.Fatalf("err = %v, want %v", err, tt.want)
				}
			} else if err != nil || out.Document.Revision != 2 || len(out.Changes) != 1 || len(out.Limits) == 0 {
				t.Fatalf("dry run = %+v, %v; want the write's document at revision 2, its one change and the limits", out, err)
			}
			if got := count(); got != before {
				t.Errorf("rows = %d after the dry run, want %d", got, before)
			}
		})
	}
}

// A consequence names at most schema.MaxPermissionConsequenceNamed people,
// the lowest ids first, and counts the rest in Others, however many the
// caller may see.
func TestDryRunPeopleBounded(t *testing.T) {
	const most = schema.MaxPermissionConsequenceNamed
	for _, tt := range []struct {
		name          string
		visible, hide int
		named, others int
	}{
		{"under the bound", most - 1, 3, most - 1, 3},
		{"at the bound", most, 0, most, 0},
		{"past the bound", most + 50, 2, most, 52},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := DryRunConsequences{visible: map[int64]string{}}
			var ids []int64
			for i := range tt.visible + tt.hide {
				id := int64(i + 1)
				ids = append(ids, id)
				if i < tt.visible {
					c.visible[id] = "p"
				}
			}
			slices.Reverse(ids)
			got := c.People(ids)
			if len(got.Named) != tt.named || got.Others != tt.others || got.Count != tt.visible+tt.hide {
				t.Fatalf("named %d, others %d, count %d; want %d, %d, %d", len(got.Named), got.Others, got.Count, tt.named, tt.others, tt.visible+tt.hide)
			}
			for i, n := range got.Named {
				if n.ID != int64(i+1) {
					t.Fatalf("named[%d] = %d, want the lowest ids first", i, n.ID)
				}
			}
		})
	}
}
