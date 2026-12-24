package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The invite-only warnings (Permissions V2 B1c, issue #2676,
// docs/design/permissions-v2/03-design.md §4.3, B1 criteria 9 and 10):
// PermissionsWarning member_links_while_invite_only in GET /v1/permissions
// and JoinWarning members_can_invite in GET /v1/join/settings are raised
// exactly when open sign-up is off and the member cell of make_member_links
// is on, whatever the setup choice; they refuse no write; and GET /v1/join,
// which an unauthenticated reader sees, says nothing of either: its body is
// byte-identical across the cell and the choice.
func TestInviteOnlyWarningsFollowTheCells(t *testing.T) {
	d := newDoorFixture(t)
	ctx := context.Background()
	d.makePublic(t, "general")

	setChoice := func(t *testing.T, choice schema.SetupChoice) {
		t.Helper()
		var by, at any
		switch choice {
		case schema.SetupChoiceOpen, schema.SetupChoiceRestricted:
			by, at = d.root.ID, int64(100)
		case schema.SetupChoiceExisting:
			at = int64(100)
		}
		if _, err := d.db.Exec(`UPDATE setup_choice SET choice = ?, chosen_by = ?, chosen_at = ? WHERE id = 1`,
			string(choice), by, at); err != nil {
			t.Fatalf("set the choice %s: %v", choice, err)
		}
	}
	setMemberLinks := func(t *testing.T, on bool) {
		t.Helper()
		doc, err := d.srv.store.Permissions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if memberCell(doc.Rows, schema.PermMakeMemberLinks) == on {
			return
		}
		if _, err := d.srv.store.PutPermissions(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.root.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision,
			Changes: []schema.PermissionChangeV1{{Permission: schema.PermMakeMemberLinks, Role: schema.PermissionRoleMember, Granted: on}}}, time.Now()); err != nil {
			t.Fatalf("member make_member_links = %t: %v", on, err)
		}
	}
	setSignup := func(t *testing.T, on bool) {
		t.Helper()
		mode := schema.OpenJoiningOff
		if on {
			mode = schema.OpenJoiningAccount
		}
		if _, err := d.srv.store.PutJoinSettings(ctx, "system", 0, schema.PutJoinSettingsRequestV1{OpenJoining: &mode, OpenChannels: &[]string{"general"}}); err != nil {
			t.Fatalf("open sign-up = %t: %v", on, err)
		}
	}

	// joinBodies is GET /v1/join's body per open sign-up setting: every case
	// with the same setting must answer the same bytes.
	joinBodies := map[bool][]byte{}
	for _, choice := range []schema.SetupChoice{schema.SetupChoicePending, schema.SetupChoiceOpen, schema.SetupChoiceRestricted, schema.SetupChoiceExisting} {
		for _, signup := range []bool{false, true} {
			for _, links := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/signup=%t/member_links=%t", choice, signup, links), func(t *testing.T) {
					setChoice(t, choice)
					setMemberLinks(t, links)
					setSignup(t, signup)
					raised := links && !signup

					rec := d.do(t, http.MethodGet, "/v1/permissions", d.rootTok, "")
					if rec.Code != http.StatusOK {
						t.Fatalf("GET /v1/permissions = %d %s", rec.Code, rec.Body)
					}
					perms := decodeBody[schema.PermissionsResponseV1](t, rec)
					if perms.SetupChoice != choice {
						t.Fatalf("setup_choice = %q, want %q", perms.SetupChoice, choice)
					}
					if got := slices.Contains(perms.Warnings, schema.PermissionsWarningMemberLinksWhileInviteOnly); got != raised {
						t.Errorf("permissions warnings %v: member_links_while_invite_only %t, want %t", perms.Warnings, got, raised)
					}
					// The two permissions warnings are each other's missing
					// direction; never both.
					if got, want := slices.Contains(perms.Warnings, schema.PermissionsWarningOpenSignupOn), !links && signup; got != want {
						t.Errorf("permissions warnings %v: open_signup_on %t, want %t", perms.Warnings, got, want)
					}

					rec = d.do(t, http.MethodGet, "/v1/join/settings", d.rootTok, "")
					if rec.Code != http.StatusOK {
						t.Fatalf("GET /v1/join/settings = %d %s", rec.Code, rec.Body)
					}
					join := decodeBody[schema.JoinSettingsResponseV1](t, rec)
					if got := slices.Contains(join.Warnings, schema.JoinWarningMembersCanInvite); got != raised {
						t.Errorf("join warnings %v: members_can_invite %t, want %t", join.Warnings, got, raised)
					}

					// GET /v1/join carries no fact derived from a cell.
					rec = d.do(t, http.MethodGet, "/v1/join", "", "")
					if rec.Code != http.StatusOK {
						t.Fatalf("GET /v1/join = %d %s", rec.Code, rec.Body)
					}
					body := bytes.Clone(rec.Body.Bytes())
					if prev, ok := joinBodies[signup]; ok && !bytes.Equal(prev, body) {
						t.Errorf("GET /v1/join changed with the cell or the choice:\n got %s\nwant %s", body, prev)
					}
					joinBodies[signup] = body
					dec := json.NewDecoder(bytes.NewReader(body))
					dec.DisallowUnknownFields()
					var info schema.JoinInfoV1
					if err := dec.Decode(&info); err != nil {
						t.Errorf("GET /v1/join is not exactly a JoinInfoV1: %v (%s)", err, body)
					}
				})
			}
		}
	}
	if bytes.Equal(joinBodies[false], joinBodies[true]) {
		t.Errorf("GET /v1/join answered the same with open sign-up on and off (%s): the test did not change the address", joinBodies[false])
	}
}

// TestInviteOnlyWarningsRefuseNoWrite: while both invite-only warnings are
// up (the defaults: open sign-up off, member links on), every write the
// warnings are about still succeeds (ADR-014 decision 5).
func TestInviteOnlyWarningsRefuseNoWrite(t *testing.T) {
	d := newDoorFixture(t)
	perms := decodeBody[schema.PermissionsResponseV1](t, d.do(t, http.MethodGet, "/v1/permissions", d.rootTok, ""))
	if !slices.Contains(perms.Warnings, schema.PermissionsWarningMemberLinksWhileInviteOnly) {
		t.Fatalf("warnings %v under the defaults, want member_links_while_invite_only", perms.Warnings)
	}
	for _, w := range []struct{ name, method, path, body string }{
		{"a join settings write", http.MethodPut, "/v1/join/settings", `{"joining_paused":true}`},
		{"a permissions write", http.MethodPut, "/v1/permissions",
			fmt.Sprintf(`{"revision":%d,"changes":[{"permission":"create_public_channels","role":"member","granted":false}]}`, perms.Revision)},
	} {
		if rec := d.do(t, w.method, w.path, d.rootTok, w.body); rec.Code != http.StatusOK {
			t.Errorf("%s with the warning up = %d %s, want 200", w.name, rec.Code, rec.Body)
		}
	}
	join := decodeBody[schema.JoinSettingsResponseV1](t, d.do(t, http.MethodGet, "/v1/join/settings", d.rootTok, ""))
	if !slices.Contains(join.Warnings, schema.JoinWarningMembersCanInvite) {
		t.Errorf("join warnings %v after the writes, want members_can_invite still", join.Warnings)
	}
}
