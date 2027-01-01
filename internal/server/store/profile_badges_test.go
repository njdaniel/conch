package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// A server from before the migration keeps its people and gets two empty
// tables that work: nothing is filled in.
func TestProfileBadgesMigration(t *testing.T) {
	ctx := context.Background()
	at := slices.IndexFunc(namedMigrations, func(m migration) bool { return m.name == "profile_badges" }) + 1
	if at == 0 {
		t.Fatal("no migration is named profile_badges")
	}
	s, _ := migrateTo(t, at-1, []string{
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(1, 'human', 'owner', 'owner', 'owner', 'operator', 1, 1, 0, 1),
			(2, 'human', 'wren', 'wren', 'wren', 'member', 0, 1, 1, 2)`,
	})
	list, err := s.ListProfileBadges(ctx)
	mustDo(t, err)
	if list == nil || len(list) != 0 {
		t.Errorf("an upgraded server's badges = %#v, want an empty list", list)
	}
	b, err := s.CreateProfileBadge(ctx, "system", schema.ProfileBadgeRequestV1{Name: "Artist", Icon: schema.ProfileBadgeIconStar, Colour: schema.ProfileBadgeColourGreen}, time.Now())
	mustDo(t, err)
	if shown, err := s.GiveProfileBadge(ctx, "system", 0, 2, b.ID, time.Now()); err != nil || !shown {
		t.Errorf("give = %v, %v", shown, err)
	}
	// The tables hold their own rules, whatever the code does.
	for _, stmt := range []string{
		`INSERT INTO principal_badges (principal_id, badge_id, given_at) VALUES (2, 1, 1)`,
		`INSERT INTO principal_badges (principal_id, badge_id, given_at) VALUES (2, 99, 1)`,
		`INSERT INTO principal_badges (principal_id, badge_id, given_at) VALUES (99, 1, 1)`,
		`DELETE FROM profile_badges`,
		`INSERT INTO profile_badges (name, name_folded, name_skeletal, icon, colour, created_at) VALUES ('x', 'artist', 'x', 'star', 'green', 1)`,
		`INSERT INTO profile_badges (name, name_folded, name_skeletal, icon, colour, created_at) VALUES ('x', 'x', '', 'star', 'green', 1)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err == nil {
			t.Errorf("the database took %s", stmt)
		}
	}
}

// No badge may look like authority (profile-badges.md §5): every reserved word
// is refused, alone and inside a longer name, in every disguise that the shape
// of a name lets through. names.AuthorityWord has the full tests; this one
// pins that a create and a change both ask it, and that a refusal writes
// nothing.
func TestProfileBadgeReservedNames(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	make := func(name string) (schema.ProfileBadgeV1, error) {
		req := schema.ProfileBadgeRequestV1{Name: name, Icon: schema.ProfileBadgeIconStar, Colour: schema.ProfileBadgeColourGreen}
		if err := req.Validate(); err != nil {
			t.Fatalf("the test's name %q never reaches the store: %v", name, err)
		}
		return s.CreateProfileBadge(ctx, "system", req, time.Now())
	}
	ok, err := make("Artist")
	mustDo(t, err)
	before, err := s.ListAuditEvents(ctx, 0, 100)
	mustDo(t, err)
	disguise := strings.NewReplacer("a", "\u0430", "e", "\u0435", "o", "\u043e", "i", "\u0456") // Cyrillic
	for _, word := range []string{
		"admin", "administrator", "operator", "owner", "moderator", "mod", "staff", "verified",
		"official", "agent", "bot", "guest", "manager", "conch", "system", "approver",
	} {
		for what, name := range map[string]string{
			"alone":          word,
			"in capitals":    strings.ToUpper(word),
			"in the middle":  "My " + word + " hat",
			"after a hyphen": "x-" + word,
			"in Cyrillic":    disguise.Replace(word),
			"with an accent": strings.Replace(strings.Replace(word, "o", "\u00f6", 1), "a", "\u00e1", 1),
			"in full width":  strings.Map(func(r rune) rune { return r - 'a' + '\uff41' }, word),
			"with dots":      strings.Join(strings.Split(word, ""), ".")[:min(24, 2*len(word)-1)],
		} {
			var reserved *BadgeNameReservedError
			if _, err := make(name); !errors.As(err, &reserved) || !errors.Is(err, ErrBadgeNameReserved) {
				t.Errorf("%s %s: %q = %v, want it refused", word, what, name, err)
			}
			if _, _, _, err := s.ChangeProfileBadge(ctx, "system", ok.ID, schema.ProfileBadgeRequestV1{Name: name, Icon: ok.Icon, Colour: ok.Colour}, time.Now()); !errors.Is(err, ErrBadgeNameReserved) {
				t.Errorf("a change to %q = %v, want it refused", name, err)
			}
		}
	}
	after, err := s.ListAuditEvents(ctx, 0, 100)
	mustDo(t, err)
	if list, err := s.ListProfileBadges(ctx); err != nil || len(list) != 1 || list[0].Name != "Artist" || len(after) != len(before) {
		t.Errorf("after the refusals: %+v, %v, %d new audit rows", list, err, len(after)-len(before))
	}
	for i, name := range []string{"Modern art", "Robot wars", "Night owl", "B-07 crew", "\u0425\u0443\u0434\u043e\u0436\u043d\u0438\u043a", "\u753b\u5bb6"} {
		if _, err := make(name); err != nil {
			t.Errorf("harmless name %d, %q = %v", i, name, err)
		}
	}
}

// A badge write and its audit row are one: when the row cannot be written,
// nothing changed and nobody is told.
func TestProfileBadgeWriteThatFailsTellsNobody(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	p, err := s.CreatePrincipal(ctx, PrincipalHuman, "wren")
	mustDo(t, err)
	b, err := s.CreateProfileBadge(ctx, "system", schema.ProfileBadgeRequestV1{Name: "Artist", Icon: schema.ProfileBadgeIconStar, Colour: schema.ProfileBadgeColourGreen}, time.Now())
	mustDo(t, err)
	_, err = s.db.ExecContext(ctx, `CREATE TRIGGER no_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'full'); END`)
	mustDo(t, err)
	if shown, err := s.GiveProfileBadge(ctx, "system", 0, p.ID, b.ID, time.Now()); err == nil || shown {
		t.Errorf("give without an audit row = %v, %v", shown, err)
	}
	_, err = s.db.ExecContext(ctx, `DROP TRIGGER no_audit`)
	mustDo(t, err)
	if shown, err := s.GiveProfileBadge(ctx, "system", 0, p.ID, b.ID, time.Now()); err != nil || !shown {
		t.Fatalf("give = %v, %v", shown, err)
	}
	_, err = s.db.ExecContext(ctx, `CREATE TRIGGER no_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'full'); END`)
	mustDo(t, err)
	if shown, err := s.RemoveProfileBadge(ctx, fmt.Sprintf("principal:%d", p.ID), p.ID, p.ID, b.ID, time.Now()); err == nil || shown {
		t.Errorf("remove without an audit row = %v, %v", shown, err)
	}
	if _, _, changed, err := s.ChangeProfileBadge(ctx, "system", b.ID, schema.ProfileBadgeRequestV1{Name: "Poet", Icon: b.Icon, Colour: b.Colour}, time.Now()); err == nil || changed {
		t.Errorf("change without an audit row = %v, %v", changed, err)
	}
	if watch, err := s.DeleteProfileBadge(ctx, "system", b.ID, time.Now()); err == nil || watch.Worn {
		t.Errorf("delete without an audit row = %+v, %v", watch, err)
	}
	list, err := s.ListProfileBadges(ctx)
	mustDo(t, err)
	if len(list) != 1 || list[0].Name != "Artist" || list[0].Holders != 1 {
		t.Errorf("after the failed writes: %+v", list)
	}
}
