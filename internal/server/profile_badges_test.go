package server

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Profile badges (issue #3790, docs/design/profile-badges.md §§5 to 8).

func badgeBody(name string, icon schema.ProfileBadgeIcon, colour schema.ProfileBadgeColour) string {
	return fmt.Sprintf(`{"name":%q,"icon":%q,"colour":%q}`, name, icon, colour)
}

func badgePathOf(principal, badge int64) string {
	return fmt.Sprintf("/v1/principals/%d/badges/%d", principal, badge)
}

// makeBadge makes a badge as the fixture's owner.
func (f *authFixture) makeBadge(t *testing.T, name string) schema.ProfileBadgeV1 {
	t.Helper()
	rec := f.do(t, http.MethodPost, "/v1/badges", f.rootTok, badgeBody(name, schema.ProfileBadgeIconStar, schema.ProfileBadgeColourGreen))
	if rec.Code != http.StatusCreated {
		t.Fatalf("make badge %q = %d %s", name, rec.Code, rec.Body)
	}
	return decodeBody[schema.ProfileBadgeV1](t, rec)
}

func (f *authFixture) want(t *testing.T, method, path, token, body string, status int, code string) *httptest.ResponseRecorder {
	t.Helper()
	rec := f.do(t, method, path, token, body)
	if code != "" {
		assertErrorBody(t, rec, status, code)
		return rec
	}
	if rec.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", method, path, rec.Code, rec.Body, status)
	}
	return rec
}

func (f *authFixture) give(t *testing.T, principal, badge int64) {
	t.Helper()
	f.want(t, http.MethodPut, badgePathOf(principal, badge), f.rootTok, "", http.StatusNoContent, "")
}

// badgeRows are the audit rows of badges, as "action subject detail".
func (f *authFixture) badgeRows(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, e := range f.audit(t) {
		if strings.HasPrefix(e.Action, "badge_") {
			out = append(out, e.Action+" "+e.Subject+" "+e.Detail)
		}
	}
	return out
}

// newBadgeRows is what fn added to badgeRows.
func (f *authFixture) newBadgeRows(t *testing.T, fn func()) []string {
	t.Helper()
	before := len(f.badgeRows(t))
	fn()
	return f.badgeRows(t)[before:]
}

// wornIn are the names of id's badges in the directory as token reads it, and
// of the one beside the name; listed is whether the row is there.
func (f *authFixture) wornIn(t *testing.T, token string, id int64) (worn []string, beside string, listed bool) {
	t.Helper()
	page := decodeBody[schema.ServerMembersResponseV1](t, f.want(t, http.MethodGet, "/v1/directory/members", token, "", http.StatusOK, ""))
	if err := page.Validate(); err != nil {
		t.Errorf("the directory page: %v", err)
	}
	for _, m := range page.Members {
		if m.ID != id {
			continue
		}
		listed = true
		for _, b := range m.Badges {
			worn = append(worn, b.Name)
			if b.Beside {
				beside += b.Name
			}
		}
	}
	return worn, beside, listed
}

// Who may do what (§6, §8). Every refusal is the same whether or not the
// badge or the person exists, for a caller who may not manage.
func TestProfileBadgeAuthority(t *testing.T) {
	f := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
	g := newGuest(t, f.srv, "", time.Hour, time.Hour, f.chanB.ID)
	badge := f.makeBadge(t, "Artist")
	other := f.makeBadge(t, "Night owl")
	for _, p := range []int64{f.member.ID, f.member2.ID, f.agent.ID, f.root.ID, f.op.ID} {
		f.give(t, p, badge.ID)
	}
	valid := badgeBody("Gardener", schema.ProfileBadgeIconLeaf, schema.ProfileBadgeColourPink)
	one := fmt.Sprintf("/v1/badges/%d", badge.ID)
	const nobody = 987654
	managed := []struct{ method, path, body string }{
		{http.MethodGet, "/v1/badges", ""},
		{http.MethodPost, "/v1/badges", valid},
		{http.MethodPut, one, valid},
		{http.MethodPut, "/v1/badges/987654", valid},
		{http.MethodDelete, one, ""},
		{http.MethodDelete, "/v1/badges/987654", ""},
		{http.MethodPut, badgePathOf(f.member.ID, other.ID), ""},
		{http.MethodPut, badgePathOf(f.member2.ID, other.ID), ""},
		{http.MethodPut, badgePathOf(nobody, nobody), ""},
		// Somebody else's, worn and not, and ids nobody has.
		{http.MethodDelete, badgePathOf(f.member2.ID, badge.ID), ""},
		{http.MethodDelete, badgePathOf(f.member2.ID, nobody), ""},
		{http.MethodDelete, badgePathOf(f.root.ID, badge.ID), ""},
		{http.MethodDelete, badgePathOf(nobody, badge.ID), ""},
	}
	refuse := func(t *testing.T, token string, code string) []string {
		t.Helper()
		var bodies []string
		for _, r := range managed {
			rec := f.want(t, r.method, r.path, token, r.body, http.StatusForbidden, code)
			bodies = append(bodies, rec.Body.String())
		}
		return bodies
	}
	got := f.newBadgeRows(t, func() {
		t.Run("a member", func(t *testing.T) {
			bodies := refuse(t, f.memberTok, "forbidden")
			for _, b := range bodies[len(bodies)-4:] {
				if b != bodies[len(bodies)-1] {
					t.Errorf("a member's refusals differ: %s and %s", b, bodies[len(bodies)-1])
				}
			}
		})
		t.Run("an agent", func(t *testing.T) {
			refuse(t, f.agTok, "forbidden")
			f.want(t, http.MethodDelete, badgePathOf(f.agent.ID, badge.ID), f.agTok, "", http.StatusForbidden, "forbidden")
		})
		t.Run("a guest", func(t *testing.T) {
			for _, r := range managed {
				if rec := f.do(t, r.method, r.path, g.Token, r.body); rec.Code != http.StatusForbidden {
					t.Errorf("%s %s = %d %s", r.method, r.path, rec.Code, rec.Body)
				}
			}
			f.want(t, http.MethodDelete, badgePathOf(g.Principal.ID, badge.ID), g.Token, "", http.StatusForbidden, schema.ErrorCodeGuestNotAllowed)
		})
		t.Run("nobody", func(t *testing.T) {
			for _, r := range managed {
				f.want(t, r.method, r.path, "", r.body, http.StatusUnauthorized, "unauthenticated")
			}
		})
		t.Run("an operator without manage_members", func(t *testing.T) {
			f.withhold(t, schema.PermManageMembers, schema.PermActAsMembers)
			for _, b := range refuse(t, f.opTok, schema.ErrorCodePermissionDenied) {
				if p := permissionOf(t, []byte(b)); p != schema.PermManageMembers {
					t.Errorf("the refusal names %q", p)
				}
			}
		})
	})
	if len(got) != 0 {
		t.Errorf("refused callers wrote %v", got)
	}

	// The store asks again, for the write that passed the route just before
	// the permission went.
	ctx, st := context.Background(), f.srv.store
	actor := fmt.Sprintf("principal:%d", f.op.ID)
	req := schema.ProfileBadgeRequestV1{Name: "Gardener", Icon: schema.ProfileBadgeIconLeaf, Colour: schema.ProfileBadgeColourPink}
	for name, call := range map[string]func() error{
		"create": func() error { _, err := st.CreateProfileBadge(ctx, actor, req, time.Now()); return err },
		"change": func() error {
			_, _, _, err := st.ChangeProfileBadge(ctx, actor, badge.ID, req, time.Now())
			return err
		},
		"delete": func() error { _, err := st.DeleteProfileBadge(ctx, actor, badge.ID, time.Now()); return err },
		"give": func() error {
			_, err := st.GiveProfileBadge(ctx, actor, f.op.ID, f.member.ID, other.ID, time.Now())
			return err
		},
	} {
		if err := call(); !errors.Is(err, store.ErrPermissionDenied) {
			t.Errorf("the store's own check of %s = %v", name, err)
		}
	}
	for name, who := range map[string]struct{ actor, target int64 }{
		"another's": {f.op.ID, f.member2.ID}, "an agent's own": {f.agent.ID, f.agent.ID}, "a guest's own": {g.Principal.ID, g.Principal.ID},
	} {
		if _, err := st.RemoveProfileBadge(ctx, fmt.Sprintf("principal:%d", who.actor), who.actor, who.target, badge.ID, time.Now()); !errors.Is(err, store.ErrManageMembersRequired) {
			t.Errorf("the store's own check of removing %s = %v", name, err)
		}
	}
	// That operator still takes off its own.
	f.want(t, http.MethodDelete, badgePathOf(f.op.ID, badge.ID), f.opTok, "", http.StatusNoContent, "")
}

// Giving and taking off, one audit row for each change and none when nothing
// changed (§6).
func TestGiveAndRemoveProfileBadge(t *testing.T) {
	f := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
	g := newGuest(t, f.srv, "", time.Hour, time.Hour, f.chanB.ID)
	a := f.makeBadge(t, "Artist")
	given := func(id int64) string { return fmt.Sprintf("badge_given principal:%d badge=%d", id, a.ID) }
	removed := func(id int64, self string) string {
		return fmt.Sprintf("badge_removed principal:%d badge=%d%s", id, a.ID, self)
	}
	const put, del = http.MethodPut, http.MethodDelete
	for _, st := range []struct {
		name   string
		method string
		token  string
		target int64
		badge  int64
		status int
		code   string
		row    string
	}{
		{"an operator gives one to a member", put, f.opTok, f.member.ID, a.ID, 204, "", given(f.member.ID)},
		{"and again", put, f.opTok, f.member.ID, a.ID, 204, "", ""},
		{"to an agent, as to a person", put, f.opTok, f.agent.ID, a.ID, 204, "", given(f.agent.ID)},
		{"to itself", put, f.opTok, f.op.ID, a.ID, 204, "", given(f.op.ID)},
		{"to an owner", put, f.opTok, f.root.ID, a.ID, 403, "forbidden", ""},
		{"an owner gives one to an owner", put, f.rootTok, f.root.ID, a.ID, 204, "", given(f.root.ID)},
		{"to a guest", put, f.opTok, g.Principal.ID, a.ID, 404, "principal_not_found", ""},
		{"to an id nobody has", put, f.opTok, 987654, a.ID, 404, "principal_not_found", ""},
		{"a badge that is not there", put, f.opTok, f.member.ID, 987654, 404, schema.ErrorCodeBadgeNotFound, ""},
		{"a badge id that is no number", put, f.opTok, f.member.ID, 0, 400, "invalid_request", ""},
		{"a person takes off their own", del, f.memberTok, f.member.ID, a.ID, 204, "", removed(f.member.ID, " self=true")},
		{"and again", del, f.memberTok, f.member.ID, a.ID, 204, "", ""},
		{"one that is not there", del, f.memberTok, f.member.ID, 987654, 204, "", ""},
		{"an operator takes off an agent's", del, f.opTok, f.agent.ID, a.ID, 204, "", removed(f.agent.ID, "")},
		{"and again", del, f.opTok, f.agent.ID, a.ID, 204, "", ""},
		{"an owner's", del, f.opTok, f.root.ID, a.ID, 403, "forbidden", ""},
		{"its own", del, f.opTok, f.op.ID, a.ID, 204, "", removed(f.op.ID, " self=true")},
		{"an owner takes off an owner's", del, f.rootTok, f.root.ID, a.ID, 204, "", removed(f.root.ID, " self=true")},
		{"from an id nobody has", del, f.opTok, 987654, a.ID, 404, "principal_not_found", ""},
	} {
		t.Run(st.name, func(t *testing.T) {
			rows := f.newBadgeRows(t, func() {
				f.want(t, st.method, badgePathOf(st.target, st.badge), st.token, "", st.status, st.code)
			})
			var want []string
			if st.row != "" {
				want = []string{st.row}
			}
			if !slices.Equal(rows, want) {
				t.Errorf("audit rows = %q, want %q", rows, want)
			}
		})
	}
}

// Making, changing and deleting, with what each refuses and records.
func TestMakeChangeDeleteProfileBadge(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	a := f.makeBadge(t, "Artist")
	b := f.makeBadge(t, "Night owl")
	if a.Name != "Artist" || a.Icon != schema.ProfileBadgeIconStar || a.Colour != schema.ProfileBadgeColourGreen || a.Beside || a.ID == b.ID {
		t.Errorf("made %+v and %+v", a, b)
	}
	f.give(t, f.alice.ID, a.ID)
	f.give(t, f.bot.ID, a.ID)
	list := func() []schema.ProfileBadgeEntryV1 {
		t.Helper()
		page := decodeBody[schema.ListProfileBadgesResponseV1](t, f.want(t, http.MethodGet, "/v1/badges", f.rootTok, "", 200, ""))
		return page.Badges
	}
	if got := list(); len(got) != 2 || got[0].ID != a.ID || got[0].Holders != 2 || got[1].Holders != 0 || got[1].Name != "Night owl" {
		t.Errorf("the list = %+v", got)
	}
	const post, put, del = http.MethodPost, http.MethodPut, http.MethodDelete
	pathA := fmt.Sprintf("/v1/badges/%d", a.ID)
	star, green := schema.ProfileBadgeIconStar, schema.ProfileBadgeColourGreen
	for _, st := range []struct {
		name, method, path, body string
		status                   int
		code, row                string
	}{
		{"no body", post, "/v1/badges", "", 400, "invalid_request", ""},
		{"an unknown field", post, "/v1/badges", `{"name":"Poet","icon":"star","colour":"green","owner":true}`, 400, "invalid_request", ""},
		{"a name that starts with a space", post, "/v1/badges", badgeBody(" Poet", star, green), 400, "invalid_request", ""},
		{"a name of 25 characters", post, "/v1/badges", badgeBody(strings.Repeat("ab", 12)+"c", star, green), 400, "invalid_request", ""},
		{"an emoji", post, "/v1/badges", badgeBody("Poet \U0001F451", star, green), 400, "invalid_request", ""},
		{"an unknown icon", post, "/v1/badges", badgeBody("Poet", "crown", green), 400, "invalid_request", ""},
		{"an unknown colour", post, "/v1/badges", badgeBody("Poet", star, "red"), 400, "invalid_request", ""},
		{"too large", post, "/v1/badges", `{"name":"` + strings.Repeat("a", 3<<20) + `"}`, 413, "request_too_large", ""},
		{"a name that is taken", post, "/v1/badges", badgeBody("Artist", star, green), 409, schema.ErrorCodeBadgeNameTaken, ""},
		{"in other capitals", post, "/v1/badges", badgeBody("ARTIST", star, green), 409, schema.ErrorCodeBadgeNameTaken, ""},
		{"with a Cyrillic letter", post, "/v1/badges", badgeBody("\u0410rtist", star, green), 409, schema.ErrorCodeBadgeNameTaken, ""},
		{"with a nought for an o", post, "/v1/badges", badgeBody("Night 0wl", star, green), 409, schema.ErrorCodeBadgeNameTaken, ""},
		{"a reserved word", post, "/v1/badges", badgeBody("Moderator", star, green), 400, schema.ErrorCodeBadgeNameReserved, ""},
		{"a badge keeps its name", put, pathA, badgeBody("Artist", schema.ProfileBadgeIconBrush, green), 200, "", fmt.Sprintf("badge_changed badge:%d icon_from=star icon_to=brush", a.ID)},
		{"nothing changes", put, pathA, badgeBody("Artist", schema.ProfileBadgeIconBrush, green), 200, "", ""},
		{"its own name in other capitals", put, pathA, badgeBody("ARTIST", schema.ProfileBadgeIconBrush, green), 200, "", fmt.Sprintf(`badge_changed badge:%d name_from="Artist" name_to="ARTIST"`, a.ID)},
		{"all three", put, pathA, badgeBody("Painter", star, schema.ProfileBadgeColourPink), 200, "", fmt.Sprintf(`badge_changed badge:%d name_from="ARTIST" name_to="Painter" icon_from=brush icon_to=star colour_from=green colour_to=pink`, a.ID)},
		{"to another's name", put, pathA, badgeBody("Night Owl", star, green), 409, schema.ErrorCodeBadgeNameTaken, ""},
		{"to a reserved word", put, pathA, badgeBody("Painter Admin", star, green), 400, schema.ErrorCodeBadgeNameReserved, ""},
		{"one that is not there", put, "/v1/badges/987654", badgeBody("Poet", star, green), 404, schema.ErrorCodeBadgeNotFound, ""},
		{"the freed name", post, "/v1/badges", badgeBody("Artist", star, green), 201, "", fmt.Sprintf(`badge_created badge:%d name="Artist" icon=star colour=green`, b.ID+1)},
		{"delete", del, pathA, "", 204, "", fmt.Sprintf(`badge_deleted badge:%d name="Painter" holders=2`, a.ID)},
		{"delete again", del, pathA, "", 404, schema.ErrorCodeBadgeNotFound, ""},
	} {
		t.Run(st.name, func(t *testing.T) {
			rows := f.newBadgeRows(t, func() { f.want(t, st.method, st.path, f.rootTok, st.body, st.status, st.code) })
			var want []string
			if st.row != "" {
				want = []string{st.row}
			}
			if !slices.Equal(rows, want) {
				t.Errorf("audit rows = %q, want %q", rows, want)
			}
		})
	}
	if worn, _, listed := f.wornIn(t, f.rootTok, f.alice.ID); !listed || len(worn) != 0 {
		t.Errorf("alice after the delete: %v", worn)
	}
	// A deleted badge's id is not used again, so an old page cannot act on
	// another badge.
	f.want(t, del, fmt.Sprintf("/v1/badges/%d", b.ID+1), f.rootTok, "", 204, "")
	if c := f.makeBadge(t, "Poet"); c.ID != b.ID+2 {
		t.Errorf("the next badge has id %d, want %d", c.ID, b.ID+2)
	}
	// The refusal says which word it read.
	rec := f.want(t, post, "/v1/badges", f.rootTok, badgeBody("The \u0430dm\u0456n crew", star, green), 400, schema.ErrorCodeBadgeNameReserved)
	if !strings.Contains(rec.Body.String(), `\"admin\"`) {
		t.Errorf("the refusal does not name the word: %s", rec.Body)
	}
}

// Both lists carry the badges, newest first and the newest beside the name, of
// a person and of an agent; the authors answer and whoami carry none (§8).
func TestProfileBadgesInMemberLists(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	ctx := context.Background()
	g := newGuest(t, f.srv, "", time.Hour, time.Hour, 1)
	first, second, third := f.makeBadge(t, "First"), f.makeBadge(t, "Second"), f.makeBadge(t, "Third")
	// Given in another order than they were made in.
	for _, b := range []int64{third.ID, first.ID, second.ID} {
		f.give(t, f.alice.ID, b)
		f.give(t, f.bot.ID, b)
	}
	legacyExec(t, f.srv, "UPDATE principal_badges SET given_at = 1000 - id") // a clock that went back changes nothing
	want := []string{"Second", "First", "Third"}
	for _, tok := range []string{f.rootTok, f.aliceTok} {
		for name, id := range map[string]int64{"alice": f.alice.ID, "the agent": f.bot.ID} {
			if worn, beside, _ := f.wornIn(t, tok, id); !slices.Equal(worn, want) || beside != "Second" {
				t.Errorf("the directory: %s wears %v, %q beside", name, worn, beside)
			}
		}
		if worn, _, _ := f.wornIn(t, tok, f.root.ID); len(worn) != 0 {
			t.Errorf("the owner wears %v", worn)
		}
	}
	for who, tok := range map[string]string{"the owner": f.rootTok, "alice": f.aliceTok, "a guest": g.Token} {
		rec := f.want(t, http.MethodGet, "/v1/channels/general/members", tok, "", 200, "")
		for _, m := range decodeBody[schema.ListChannelMembersResponseV1](t, rec).Members {
			var worn []string
			for i, b := range m.Badges {
				worn = append(worn, b.Name)
				if b.Beside != (i == 0) {
					t.Errorf("%s: badge %d of %s: beside = %v", who, i, m.Name, b.Beside)
				}
			}
			if wears := m.PrincipalID == f.alice.ID || m.PrincipalID == f.bot.ID; wears != slices.Equal(worn, want) || !wears && worn != nil {
				t.Errorf("%s reads that %s wears %v", who, m.Name, worn)
			}
			if err := m.Validate(); err != nil {
				t.Errorf("%s: %v", m.Name, err)
			}
		}
		if n := strings.Count(rec.Body.String(), `"badges"`); n != 2 {
			t.Errorf("%d rows name badges, want the two that wear some: %s", n, rec.Body)
		}
	}
	if _, err := f.srv.store.InsertMessage(ctx, 1, f.alice.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{fmt.Sprintf("/v1/channels/general/authors?ids=%d,%d", f.alice.ID, f.bot.ID), "/v1/whoami"} {
		if rec := f.want(t, http.MethodGet, path, f.aliceTok, "", 200, ""); strings.Contains(rec.Body.String(), "badges") {
			t.Errorf("GET %s carries badges: %s", path, rec.Body)
		}
	}
}

// Disabling keeps the badges and shows none, and re-enabling brings them back;
// hiding takes them off for good, with no row of their own (§7).
func TestProfileBadgesDisableAndHide(t *testing.T) {
	f := newHideFixture(t)
	a, late := f.makeBadge(t, "Artist"), f.makeBadge(t, "Late")
	f.give(t, f.dave.ID, a.ID)
	f.give(t, f.agentA.ID, a.ID)
	rowOf := func(id int64) (m schema.ChannelMemberV1, listed bool) {
		page := decodeBody[schema.ListChannelMembersResponseV1](t, f.want(t, http.MethodGet, "/v1/channels/hide-a/members", f.rootTok, "", 200, ""))
		return listsMember(schema.ChannelMembersV1{Members: page.Members}, id)
	}
	act := func(id int64, what string) {
		t.Helper()
		if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/principals/%d/%s", id, what), f.rootTok, ""); rec.Code >= 300 {
			t.Fatalf("%s = %d %s", what, rec.Code, rec.Body)
		}
	}
	holders := func(badge int64) int64 {
		for _, b := range decodeBody[schema.ListProfileBadgesResponseV1](t, f.want(t, http.MethodGet, "/v1/badges", f.rootTok, "", 200, "")).Badges {
			if b.ID == badge {
				return b.Holders
			}
		}
		return -1
	}
	v := f.subscribe(map[string]store.Principal{"root": f.root, "zed": f.zed, "bob": f.bob})
	rows := f.newBadgeRows(t, func() {
		for _, id := range []int64{f.dave.ID, f.agentA.ID} {
			act(id, "disable")
			if m, _ := rowOf(id); len(m.Badges) != 0 {
				t.Errorf("%d, disabled, still shows %v", id, m.Badges)
			}
		}
	})
	if len(rows) != 0 || holders(a.ID) != 2 {
		t.Errorf("a disable wrote %v and left %d holders", rows, holders(a.ID))
	}
	// One given now waits, and tells nobody; so does a change of a badge that
	// only disabled accounts hold.
	v.owed()
	f.give(t, f.dave.ID, late.ID)
	f.want(t, http.MethodPut, fmt.Sprintf("/v1/badges/%d", a.ID), f.rootTok, badgeBody("Painter", "brush", "pink"), 200, "")
	if got := v.owed(); len(got) != 0 {
		t.Errorf("badges nobody shows owed the directory signal to %v", got)
	}
	act(f.dave.ID, "enable")
	if m, _ := rowOf(f.dave.ID); len(m.Badges) != 2 || m.Badges[0].Name != "Late" || m.Badges[1].Name != "Painter" {
		t.Errorf("dave, enabled again, wears %v", m.Badges)
	}
	rows = f.newBadgeRows(t, func() { act(f.dave.ID, "hide") })
	if len(rows) != 0 || holders(a.ID) != 1 || holders(late.ID) != 0 {
		t.Errorf("a hide wrote %v and left %d and %d holders", rows, holders(a.ID), holders(late.ID))
	}
	f.want(t, http.MethodPut, badgePathOf(f.dave.ID, a.ID), f.rootTok, "", 404, "principal_not_found")
	act(f.dave.ID, "enable")
	if worn, _, _ := f.wornIn(t, f.rootTok, f.dave.ID); len(worn) != 0 {
		t.Errorf("dave, back from hidden, wears %v", worn)
	}
}

// Every change reaches the clients that show it, and the directory signal goes
// only to who may know a wearer (§7). zed and dave are in A, bob in B, carol in
// nothing.
func TestProfileBadgeSignals(t *testing.T) {
	f := newHideFixture(t)
	a, b := f.makeBadge(t, "Artist"), f.makeBadge(t, "Belgium trip")
	everyone := map[string]store.Principal{"root": f.root, "zed": f.zed, "bob": f.bob, "carol": f.carol, "dave": f.dave, "agent": f.agentA}
	humans := []string{"bob", "carol", "dave", "root", "zed"}
	v := f.subscribe(everyone)
	rosters := func() int {
		n := 0
		for _, sub := range v {
			sub.hub.mu.Lock()
			if sub.roster {
				n++
			}
			sub.roster = false
			sub.hub.mu.Unlock()
		}
		return n
	}
	pathA, pathB := fmt.Sprintf("/v1/badges/%d", a.ID), fmt.Sprintf("/v1/badges/%d", b.ID)
	const put, del = http.MethodPut, http.MethodDelete
	owns := []string{"dave", "root", "zed"}
	for _, st := range []struct {
		name               string
		open               bool // members see the directory
		method, path, body string
		owed               []string // nil: no signal of either kind
	}{
		{"a badge nobody wears changes", false, put, pathA, badgeBody("Painter", "star", "green"), nil},
		{"zed gets one", false, put, badgePathOf(f.zed.ID, a.ID), "", owns},
		{"and again", false, put, badgePathOf(f.zed.ID, a.ID), "", nil},
		{"bob gets another", false, put, badgePathOf(f.bob.ID, b.ID), "", []string{"bob", "root"}},
		{"zed's badge changes", false, put, pathA, badgeBody("Sculptor", "star", "green"), owns},
		{"to the same", false, put, pathA, badgeBody("Sculptor", "star", "green"), nil},
		{"bob's changes", false, put, pathB, badgeBody("Belgium", "star", "green"), []string{"bob", "root"}},
		{"the agent of A gets bob's", false, put, badgePathOf(f.agentA.ID, b.ID), "", owns},
		{"a badge of both channels changes", false, put, pathB, badgeBody("Bruges", "star", "green"), []string{"bob", "dave", "root", "zed"}},
		{"the agent's is taken off", false, del, badgePathOf(f.agentA.ID, b.ID), "", owns},
		{"what nobody wears is taken off", false, del, badgePathOf(f.agentA.ID, b.ID), "", nil},
		{"bob's is deleted", false, del, pathB, "", []string{"bob", "root"}},
		{"with the directory on, a badge changes", true, put, pathA, badgeBody("Mason", "star", "green"), humans},
		{"and is deleted", true, del, pathA, "", humans},
	} {
		t.Run(st.name, func(t *testing.T) {
			f.membersSee(t, st.open)
			v.owed()
			rosters()
			rec := f.do(t, st.method, st.path, f.rootTok, st.body)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if got := v.owed(); !slices.Equal(got, st.owed) {
				t.Errorf("the directory signal is owed to %v, want %v", got, st.owed)
			}
			// Every socket reads its own channel's list again, and sends it only
			// when it differs.
			if got, want := rosters(), len(everyone); st.owed == nil && got != 0 || st.owed != nil && got != want {
				t.Errorf("%d sockets owed a member list", got)
			}
		})
	}
}

// An open client is sent the new list; a client of a channel without a wearer
// is sent nothing.
func TestProfileBadgeMembersFrame(t *testing.T) {
	f := newHideFixture(t)
	f.membersSee(t, false)
	a := f.makeBadge(t, "Artist")
	base := wsTestServer(t, f.srv)
	zed := dialEvents(t, base, "/v1/events/ws?channel=hide-a", f.zedTok)
	bob := dialEvents(t, base, "/v1/events/ws?channel=hide-b", f.bobTok)
	zed.next()
	bob.next()
	shows := func(want string) func(eventFrame) bool {
		return isMembers(func(d schema.ChannelMembersV1) bool {
			m, _ := listsMember(d, f.dave.ID)
			got := ""
			for _, b := range m.Badges {
				got += b.Name
			}
			return got == want
		})
	}
	f.give(t, f.dave.ID, a.ID)
	zed.until("dave's badge", shows("Artist"))
	f.want(t, http.MethodPut, fmt.Sprintf("/v1/badges/%d", a.ID), f.rootTok, badgeBody("Painter", "brush", "pink"), 200, "")
	zed.until("its new name", shows("Painter"))
	f.want(t, http.MethodDelete, badgePathOf(f.dave.ID, a.ID), f.daveTok, "", 204, "")
	zed.until("dave without it", shows(""))
	f.give(t, f.dave.ID, a.ID)
	zed.until("dave's badge again", shows("Painter"))
	f.want(t, http.MethodDelete, fmt.Sprintf("/v1/badges/%d", a.ID), f.rootTok, "", 204, "")
	zed.until("dave after the delete", shows(""))
	// A change that bob is told of ends the wait for what he must not be.
	f.want(t, http.MethodPut, fmt.Sprintf("/v1/channels/hide-b/members/%d", f.carol.ID), f.rootTok, "", 204, "")
	seen := bob.until("the barrier", isMembers(func(d schema.ChannelMembersV1) bool {
		_, ok := listsMember(d, f.carol.ID)
		return ok
	}))
	lists := 0
	for _, fr := range seen {
		if fr.schema == schema.ChannelMembersSchemaV1 {
			lists++
		}
	}
	if lists != 1 {
		t.Errorf("bob was sent %d member lists, want the one with carol: %v", lists, seen)
	}
}

// With the directory off, a member's own list holds nobody they may not know,
// so no badge of one; with it on, it does.
func TestProfileBadgesFollowTheDirectory(t *testing.T) {
	f := newHideFixture(t)
	a := f.makeBadge(t, "Belgium trip")
	f.give(t, f.bob.ID, a.ID)
	for _, open := range []bool{false, true} {
		f.membersSee(t, open)
		rec := f.want(t, http.MethodGet, "/v1/directory/members", f.zedTok, "", 200, "")
		if got := strings.Contains(rec.Body.String(), "Belgium"); got != open {
			t.Errorf("directory on = %v: zed's answer names bob's badge = %v", open, got)
		}
		if worn, _, listed := f.wornIn(t, f.zedTok, f.bob.ID); listed != open || (len(worn) == 1) != open {
			t.Errorf("directory on = %v: bob listed = %v, wearing %v", open, listed, worn)
		}
	}
}

// The 51st badge and the 11th on one wearer are refused, also when requests
// race (§8).
func TestProfileBadgeLimits(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	race := func(n int, call func(i int) *httptest.ResponseRecorder) map[int]int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		got := map[int]int{}
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := call(i)
				if rec.Code == http.StatusConflict && !strings.Contains(rec.Body.String(), schema.ErrorCodeTooManyBadges) {
					t.Errorf("%s", rec.Body)
				}
				mu.Lock()
				defer mu.Unlock()
				got[rec.Code]++
			}()
		}
		wg.Wait()
		return got
	}
	club := func(i int) string { return fmt.Sprintf("Club %d", i) }
	var ids []int64
	for i := range schema.MaxProfileBadges - 1 {
		ids = append(ids, f.makeBadge(t, club(i)).ID)
	}
	if got := race(8, func(i int) *httptest.ResponseRecorder {
		return f.do(t, http.MethodPost, "/v1/badges", f.rootTok, badgeBody(club(100+i), "star", "green"))
	}); got[201] != 1 || got[409] != 7 {
		t.Errorf("eight requests for the last badge = %v, want one 201 and seven 409", got)
	}
	// The name is looked at first, so a full server still says what is wrong
	// with it; and a full server's badges can be changed.
	f.want(t, http.MethodPost, "/v1/badges", f.rootTok, badgeBody("Staff", "star", "green"), 400, schema.ErrorCodeBadgeNameReserved)
	f.want(t, http.MethodPut, fmt.Sprintf("/v1/badges/%d", ids[0]), f.rootTok, badgeBody("Poet", "star", "green"), 200, "")

	for _, id := range ids[:schema.MaxProfileBadgesPerPrincipal-1] {
		f.give(t, f.alice.ID, id)
	}
	rest := ids[schema.MaxProfileBadgesPerPrincipal-1:]
	if got := race(8, func(i int) *httptest.ResponseRecorder {
		return f.do(t, http.MethodPut, badgePathOf(f.alice.ID, rest[i]), f.rootTok, "")
	}); got[204] != 1 || got[409] != 7 {
		t.Errorf("eight requests for alice's tenth = %v, want one 204 and seven 409", got)
	}
	if worn, _, _ := f.wornIn(t, f.aliceTok, f.alice.ID); len(worn) != schema.MaxProfileBadgesPerPrincipal {
		t.Errorf("alice wears %d", len(worn))
	}
	// One she wears already is no eleventh.
	f.give(t, f.alice.ID, ids[0])
	f.give(t, f.bot.ID, rest[20])
}

// An open server, with nobody signed in, answers as it does for its other
// operator writes: as the system.
func TestProfileBadgesWithAuthOff(t *testing.T) {
	f := newAuthFixture(t, AuthOff)
	rec := f.want(t, http.MethodPost, "/v1/badges", "", badgeBody("Artist", "star", "green"), 201, "")
	id := decodeBody[schema.ProfileBadgeV1](t, rec).ID
	f.want(t, http.MethodPut, badgePathOf(f.alice.ID, id), "", "", 204, "")
	f.want(t, http.MethodDelete, badgePathOf(f.alice.ID, id), "", "", 204, "")
	if rows := f.badgeRows(t); len(rows) != 3 || strings.Contains(rows[2], "self") {
		t.Errorf("audit rows = %q", rows)
	}
}

// A badge gives no rights (§5). Nothing but the badge file touches the two
// tables, the two member lists read them through its fragment, and the hide
// clears them through its function; and only those lists and the member
// document handle a member's badges. A new use fails here until somebody
// decides that it does not make a badge mean anything.
func TestProfileBadgesDecideNothing(t *testing.T) {
	type use struct{ file, fn, name string }
	allowed := map[use]bool{
		{"store/store.go", "<package>", `"profile_badges"`}:                  false,
		{"store/store.go", "<package>", "profileBadgesMigration"}:            false,
		{"store/directory.go", "listDirectoryTx", "profileBadgesSQL"}:        false,
		{"store/directory.go", "listDirectoryTx", "profileBadgesOf"}:         false,
		{"store/directory.go", "listDirectoryTx", "Badges"}:                  false,
		{"store/members.go", "Store.ListChannelMembers", "profileBadgesSQL"}: false,
		{"store/members.go", "Store.listChannelMembers", "profileBadgesOf"}:  false,
		{"store/members.go", "Store.listChannelMembers", "Badges"}:           false,
		{"store/members.go", "<package>", "Badges"}:                          false,
		{"store/hide.go", "Store.HidePrincipal", "deleteProfileBadgesTx"}:    false,
		{"members.go", "memberDoc", "Badges"}:                                false,
	}
	names := []string{"profileBadgesMigration", "profileBadgesSQL", "profileBadgesOf", "profileBadgeTx", "deleteProfileBadgesTx", "badgeWatchTx", "wearsInListsSQL", "ListProfileBadges", "Badges"}
	authoritySources(t, func(_ *token.FileSet, rel string, file *ast.File) {
		if rel == "store/profile_badges.go" || rel == "profile_badges.go" {
			return
		}
		for _, decl := range file.Decls {
			fn := "<package>"
			if fd, ok := decl.(*ast.FuncDecl); ok {
				fn = funcName(fd)
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				name := ""
				switch x := n.(type) {
				case *ast.BasicLit:
					if strings.Contains(x.Value, "profile_badges") || strings.Contains(x.Value, "principal_badges") {
						name = x.Value
					}
				case *ast.Ident:
					if slices.Contains(names, x.Name) {
						name = x.Name
					}
				}
				if name == "" {
					return true
				}
				u := use{rel, fn, name}
				if _, ok := allowed[u]; !ok {
					t.Errorf("%s: %s uses %s: a badge gives no rights, and only the member lists may read one", rel, fn, name)
				}
				allowed[u] = true
				return true
			})
		}
	})
	for u, seen := range allowed {
		if !seen {
			t.Errorf("%+v is allowed and not in the code", u)
		}
	}
}

// badgeReaders is every function that reads somebody's badges, itself or
// through a function it calls, with what it shows them for. A handler is the
// end of a chain, and so is the events socket's sendRoster.
var badgeReaders = map[[2]string]string{
	{"store/directory.go", "listDirectoryTx"}:                      "the directory",
	{"store/directory.go", "Store.ListDirectory"}:                  "the directory",
	{"store/directory.go", "Store.ListDirectoryForAgent"}:          "the directory, as an agent sees it",
	{"store/members.go", "Store.ListChannelMembers"}:               "a channel's member list",
	{"store/joined_reads.go", "Store.JoinedListChannelMembers"}:    "a channel's member list, read once for several sockets",
	{"store/profile_badges.go", "Store.WornBadges"}:                "one row of a member list",
	{"profile_badges.go", "Server.shownMember"}:                    "one row of a member list, after the write",
	{"directory.go", "Server.handleListDirectoryMembers"}:          "the directory",
	{"members.go", "Server.handleListChannelMembers"}:              "a channel's member list",
	{"members.go", "Server.handleAddChannelMemberByName"}:          "the row of who was added",
	{"events_ws.go", "eventsStream.membersFrame"}:                  "the member list on the events socket",
	{"events_ws.go", "eventsStream.sendMembers"}:                   "the member list on the events socket",
	{"events_ws.go", "eventsStream.sendRoster"}:                    "the member list on the events socket: the end of this chain",
	{"channel_join.go", "Server.handleJoinChannel"}:                "the joiner's own row",
	{"temporary_room_access.go", "Server.handleJoinTemporaryRoom"}: "the joiner's own row",
}

// TestNothingDecidesByReadingABadge follows the reads of badges through the
// functions that call them, which TestProfileBadgesDecideNothing does not: a
// check that reads a member's row with its badges fails when one of them can't
// be read, and could come to ask for one. Every function on the way is in
// badgeReaders or fails here. A check reads channelMemberTx or
// ListChannelMembersBare, which carry none.
func TestNothingDecidesByReadingABadge(t *testing.T) {
	type fn struct{ file, name string }
	uses := map[fn]map[string]bool{}
	collect := func(rel string, file *ast.File) {
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			k := fn{rel, funcName(fd)}
			uses[k] = map[string]bool{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					uses[k][id.Name] = true
				}
				return true
			})
		}
	}
	authoritySources(t, func(_ *token.FileSet, rel string, file *ast.File) { collect(rel, file) })
	commands, err := filepath.Glob("../../cmd/conchd/*.go")
	if err != nil || len(commands) == 0 {
		t.Fatalf("the sources of conchd: %v, %v", commands, err)
	}
	for _, path := range commands {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		collect(strings.TrimPrefix(filepath.ToSlash(path), "../../"), file)
	}
	// A reader that is not listed is followed one step more, so that the
	// failure says who came to read badges through it.
	type step struct {
		name     string
		unlisted bool
	}
	seen, queue := map[fn]bool{}, []step{{name: "profileBadgesSQL"}}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		for k, names := range uses {
			if !names[at.name] || seen[k] {
				continue
			}
			_, name, method := strings.Cut(k.name, ".")
			if !method {
				name = k.name
			}
			if name == at.name {
				continue
			}
			listed := badgeReaders[[2]string{k.file, k.name}] != ""
			if !listed && k.name == "Server.routeTable" {
				continue
			}
			seen[k] = true
			if !listed {
				t.Errorf("%s: %s reads badges through %s: read the row without them, or list it in badgeReaders with what it shows", k.file, k.name, at.name)
			}
			if k.name != "eventsStream.sendRoster" && (listed || !at.unlisted) {
				queue = append(queue, step{name, !listed})
			}
		}
	}
	for k := range badgeReaders {
		if !seen[fn{k[0], k[1]}] {
			t.Errorf("badgeReaders lists %s %s, which reads no badge", k[0], k[1])
		}
	}
}

// A badge that can't be read costs its wearer nothing but the badge: posting
// where only managers may, adding them and their joining work as if they wore
// none. So does the list that a rename and the AI administrator's set-up read.
func TestDamagedProfileBadgeStopsNoWrite(t *testing.T) {
	f := newHideFixture(t)
	ctx := context.Background()
	a := f.makeBadge(t, "Artist")
	for _, p := range []store.Principal{f.zed, f.carol, f.bob} {
		f.give(t, p.ID, a.ID)
	}
	// What an add and a join answer is the row of the list, badge and all.
	shown := func(body []byte, want int) {
		t.Helper()
		if n := strings.Count(string(body), `"Artist"`); n != want {
			t.Errorf("the answer shows the badge %d times, want %d: %s", n, want, body)
		}
	}
	join := func(tok string, status, want int) {
		t.Helper()
		shown(f.want(t, http.MethodPost, "/v1/channels/hide-c/join", tok, "", status, "").Body.Bytes(), want)
	}
	add := func(channel, name string, status, want int) {
		t.Helper()
		shown(f.want(t, http.MethodPost, "/v1/channels/"+channel+"/members", f.rootTok, fmt.Sprintf(`{"name":%q}`, name), status, "").Body.Bytes(), want)
	}
	join(f.zedTok, http.StatusCreated, 1)
	add("hide-c", "carol", http.StatusCreated, 1)

	legacyExec(t, f.srv, "UPDATE profile_badges SET icon = x'00ff' WHERE id = ?", a.ID)
	if _, err := f.srv.store.WornBadges(ctx, f.zed.ID); err == nil {
		t.Fatal("the damaged badge can still be read: the test shows nothing")
	}
	legacyExec(t, f.srv, "UPDATE channels SET posting = 'managers' WHERE id = ?", f.chA.ID)
	f.want(t, http.MethodPost, "/v1/channels/hide-a/messages", f.zedTok, fmt.Sprintf(`{"author_id":%d,"body":"hello"}`, f.zed.ID), http.StatusCreated, "")
	f.want(t, http.MethodPost, "/v1/channels/hide-a/messages", f.daveTok, fmt.Sprintf(`{"author_id":%d,"body":"hello"}`, f.dave.ID), http.StatusForbidden, schema.ErrorCodeChannelAnnouncementOnly)
	join(f.zedTok, http.StatusOK, 0)
	join(f.bobTok, http.StatusCreated, 0)
	add("hide-c", "carol", http.StatusOK, 0)
	add("hide-a", "carol", http.StatusCreated, 0)
	members, err := f.srv.store.ListChannelMembersBare(ctx, f.chA.ID)
	if err != nil || len(members) != 5 {
		t.Errorf("the bare list of A = %d members, %v", len(members), err)
	}
}
