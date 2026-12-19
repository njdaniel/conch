package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #1016 (ADR-014 A4, design §7.3, §7.5, §8.5): a role-level change of
// make_member_links or act_as_members suspends the links of the makers it
// affects, rather than closing them, and each change writes one audit row per
// link. This includes v2 member links and legacy personal invites (#2573).
// The per-person may_invite brake keeps its close-on-off rule.

// auditRowsFor lists the audit events for an action.
func auditRowsFor(t *testing.T, f *authFixture, action string) []store.AuditEvent {
	t.Helper()
	return auditRows(t, f, action)
}

// subjects maps each audit subject to its actor and detail.
func subjects(rows []store.AuditEvent) map[string]string {
	out := map[string]string{}
	for _, e := range rows {
		out[e.Subject] = e.Actor + " " + e.Detail
	}
	return out
}

func TestRoleChangeSuspendsMemberLinks(t *testing.T) {
	for _, tt := range []struct {
		name string
		v2   bool
	}{
		{"legacy personal invites", false},
		{"v2 member links", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testRoleChangeSuspendsMemberLinks(t, tt.v2)
		})
	}
}

func testRoleChangeSuspendsMemberLinks(t *testing.T, v2 bool) {
	ctx := context.Background()
	f := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
	now := time.Now()
	owner := fmt.Sprintf("principal:%d", f.root.ID)
	if _, err := f.srv.store.SetMayInvite(ctx, owner, f.member.ID, true); err != nil {
		t.Fatal(err)
	}
	mk := func(maker store.Principal, maxUses *int64) (id int64, hash string) {
		t.Helper()
		actor := fmt.Sprintf("principal:%d", maker.ID)
		if v2 {
			inv, err := f.srv.store.CreateMemberLink(ctx, actor, maker.ID,
				schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, MaxUses: maxUses}, store.InviteOptions{}, now)
			if err != nil {
				t.Fatalf("%s makes a member link: %v", maker.Name, err)
			}
			return inv.Invite.ID, store.HashInviteCode(inv.Code)
		}
		inv, err := f.srv.store.CreateInvite(ctx, actor, maker.ID,
			schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{"channel-b"}}, store.InviteOptions{}, now)
		if err != nil {
			t.Fatalf("%s makes a link: %v", maker.Name, err)
		}
		return inv.Invite.ID, store.HashInviteCode(inv.Code)
	}
	a, hashA := mk(f.member, nil)
	b, hashB := mk(f.member, nil)
	closed, _ := mk(f.member, nil)
	if _, err := f.srv.store.CloseInvite(ctx, owner, f.root.ID, closed, now); err != nil {
		t.Fatal(err)
	}
	// Backdate a link to exercise expiry without waiting for the clock.
	expired, _ := mk(f.member, nil)
	legacyExec(t, f.srv, "UPDATE invites SET created_at = ?, expires_at = ? WHERE id = ?",
		now.Add(-time.Hour).UnixMilli(), now.Add(-time.Minute).UnixMilli(), expired)
	one := int64(1)
	_, hashUsed := mk(f.member, &one)
	if _, err := f.srv.store.RedeemInvite(ctx, hashUsed, "first-joiner", now); err != nil {
		t.Fatalf("spend the only use of a link: %v", err)
	}
	_, hashOp := mk(f.op, nil)
	subj := func(id int64) string { return fmt.Sprintf("invite:%d", id) }

	put := func(granted bool) {
		t.Helper()
		res := f.putPermissions(t, f.rootTok, schema.PutPermissionsRequestV1{Revision: revisionOf(t, f), Changes: []schema.PermissionChangeV1{
			{Permission: schema.PermMakeMemberLinks, Role: schema.PermissionRoleMember, Granted: granted}}})
		if res.code != http.StatusOK {
			t.Fatalf("PUT make_member_links=%t: %d %s", granted, res.code, res.body)
		}
	}
	usable := func(hash string) error {
		_, err := f.srv.store.PreviewInvite(ctx, hash, now)
		return err
	}
	checkAudit := func(action string) {
		t.Helper()
		events := auditRowsFor(t, f.authFixture, action)
		rows := subjects(events)
		if len(events) != 2 || rows[subj(a)] == "" || rows[subj(b)] == "" {
			t.Errorf("%s: got %d rows %v, want one each for %s and %s", action, len(events), rows, subj(a), subj(b))
		}
		for _, e := range events {
			if e.Actor != "system" || !strings.Contains(e.Detail, "reason=permission") {
				t.Errorf("%s for %s: actor %q and detail %q, want system and reason=permission", action, e.Subject, e.Actor, e.Detail)
			}
		}
	}

	put(false)
	for _, h := range []string{hashA, hashB} {
		if err := usable(h); !errors.Is(err, store.ErrInviteInvalid) {
			t.Errorf("preview of a suspended link = %v, want invalid", err)
		}
		if _, err := f.srv.store.RedeemInvite(ctx, h, "newcomer", now); !errors.Is(err, store.ErrInviteInvalid) {
			t.Errorf("redeeming a suspended link = %v, want invalid", err)
		}
	}
	if err := usable(hashOp); err != nil {
		t.Errorf("an operator's link, whose cell is on, = %v, want usable", err)
	}
	// Only the two open links made by the member change standing.
	checkAudit(store.AuditInviteSuspended)
	// No links close during suspension.
	if n := len(auditRowsFor(t, f.authFixture, store.AuditInviteClosed)); n != 1 {
		t.Errorf("%d invite_closed rows, want 1 (the one closed by hand)", n)
	}

	// A change that does not touch the cell writes nothing more.
	if res := f.putPermissions(t, f.rootTok, schema.PutPermissionsRequestV1{Revision: revisionOf(t, f), Changes: []schema.PermissionChangeV1{
		{Permission: schema.PermCreatePrivateChannels, Role: schema.PermissionRoleMember, Granted: false}}}); res.code != http.StatusOK {
		t.Fatalf("PUT: %d %s", res.code, res.body)
	}
	if n := len(auditRowsFor(t, f.authFixture, store.AuditInviteSuspended)); n != 2 {
		t.Errorf("%d invite_suspended rows after an unrelated change, want 2", n)
	}

	put(true)
	checkAudit(store.AuditInviteResumed)
	for _, h := range []string{hashA, hashB} {
		if err := usable(h); err != nil {
			t.Errorf("preview after the permission returned = %v, want usable", err)
		}
	}

	// The per-person brake is not the permission: turning it off closes the
	// member's links for good (ADR-013), and giving it back revives none.
	if _, err := f.srv.store.SetMayInvite(ctx, owner, f.member.ID, false); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{hashA, hashB} {
		if err := usable(h); !errors.Is(err, store.ErrInviteInvalid) {
			t.Errorf("preview after the brake closed the link = %v, want invalid", err)
		}
	}
	if n := len(auditRowsFor(t, f.authFixture, store.AuditInviteClosed)); n != 3 {
		t.Errorf("%d invite_closed rows, want 3 (the hand-closed link and the brake's two)", n)
	}
	if _, err := f.srv.store.SetMayInvite(ctx, owner, f.member.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := usable(hashA); !errors.Is(err, store.ErrInviteInvalid) {
		t.Errorf("a link the brake closed, after the brake came back = %v, want still invalid", err)
	}
	if n := len(auditRowsFor(t, f.authFixture, store.AuditInviteResumed)); n != 2 {
		t.Errorf("%d invite_resumed rows after the brake came back, want 2: closing is not suspending", n)
	}
}

func TestRoleChangeSuspendsSignInLinks(t *testing.T) {
	ctx := context.Background()
	f := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
	now := time.Now()
	mk := func(purpose schema.SignInLinkPurpose) (int64, string) {
		t.Helper()
		l, err := f.srv.store.CreateSignInLink(ctx, "system", f.op.ID, f.member2.ID, schema.CreateSignInLinkRequestV1{Purpose: purpose}, now)
		if err != nil {
			t.Fatalf("operator makes a %s link: %v", purpose, err)
		}
		return l.SignInLink.ID, store.HashSignInLinkCode(l.Code)
	}
	signIn, hashSignIn := mk(schema.SignInLinkPurposeSignIn)
	reset, hashReset := mk(schema.SignInLinkPurposeReset)
	enroll, hashEnroll := mk(schema.SignInLinkPurposeEnrollment)
	subj := func(id int64) string { return fmt.Sprintf("sign_in_link:%d", id) }
	put := func(granted bool) {
		t.Helper()
		res := f.putPermissions(t, f.rootTok, schema.PutPermissionsRequestV1{Revision: revisionOf(t, f), Changes: []schema.PermissionChangeV1{
			{Permission: schema.PermActAsMembers, Role: schema.PermissionRoleOperator, Granted: granted}}})
		if res.code != http.StatusOK {
			t.Fatalf("PUT act_as_members=%t: %d %s", granted, res.code, res.body)
		}
	}

	put(false)
	for _, h := range []string{hashSignIn, hashReset, hashEnroll} {
		if _, err := f.srv.store.PreviewSignInLink(ctx, h, now); !errors.Is(err, store.ErrSignInLinkInvalid) {
			t.Errorf("preview of a suspended link = %v, want invalid", err)
		}
	}
	// Redeemed after the maker lost act_as_members: refused.
	if _, err := f.srv.store.RedeemSignInLink(ctx, hashSignIn, now); !errors.Is(err, store.ErrSignInLinkInvalid) {
		t.Errorf("redeeming a link whose maker lost act_as_members = %v, want invalid", err)
	}
	rows := subjects(auditRowsFor(t, f.authFixture, "sign_in_link_suspended"))
	if len(rows) != 3 || rows[subj(signIn)] == "" || rows[subj(reset)] == "" || rows[subj(enroll)] == "" {
		t.Fatalf("sign_in_link_suspended rows = %v, want one each for %s, %s and %s", rows, subj(signIn), subj(reset), subj(enroll))
	}
	for s, r := range rows {
		if !strings.HasPrefix(r, "system ") || !strings.Contains(r, "reason=permission") {
			t.Errorf("%s: row %q, want actor system and reason=permission", s, r)
		}
	}
	// Nothing closed.
	if n := len(auditRowsFor(t, f.authFixture, store.AuditSignInLinkClosed)); n != 0 {
		t.Errorf("%d sign_in_link_closed rows, want none", n)
	}

	put(true)
	resumed := subjects(auditRowsFor(t, f.authFixture, "sign_in_link_resumed"))
	if len(resumed) != 3 || resumed[subj(signIn)] == "" || resumed[subj(reset)] == "" || resumed[subj(enroll)] == "" {
		t.Fatalf("sign_in_link_resumed rows = %v, want one each", resumed)
	}
	// After the permission is regained it works.
	if _, err := f.srv.store.PreviewSignInLink(ctx, hashSignIn, now); err != nil {
		t.Errorf("preview after the permission returned = %v, want usable", err)
	}
	if _, err := f.srv.store.RedeemSignInLink(ctx, hashSignIn, now); err != nil {
		t.Errorf("redeeming after the permission returned = %v, want it to work", err)
	}
}

// TestCreateInviteByPermissionAndBrake: POST /v2/invites by a member whose role cell is
// off, whose brake is off, or both, and by an operator with may_invite = 0
// (who still makes links, the brake binding members only) and an owner with
// a stored brake. One code, invite_not_allowed, naming make_member_links,
// whichever check said no (design §7.4, §5).
func TestCreateInviteByPermissionAndBrake(t *testing.T) {
	const link = `{"kind":"member"}`
	tests := []struct {
		name  string
		who   string // member, operator or owner
		setup func(t *testing.T, f *restrictedFixture)
		want  int
	}{
		{"member, role cell on, brake on", "member", func(t *testing.T, f *restrictedFixture) { f.mayInvite(t, f.member, true) }, http.StatusCreated},
		{"member, role cell off, brake on", "member", func(t *testing.T, f *restrictedFixture) {
			f.mayInvite(t, f.member, true)
			f.memberLinks(t)
		}, http.StatusForbidden},
		{"member, role cell on, brake off", "member", func(t *testing.T, f *restrictedFixture) {}, http.StatusForbidden},
		{"member, role cell off and brake off", "member", func(t *testing.T, f *restrictedFixture) { f.memberLinks(t) }, http.StatusForbidden},
		{"operator with may_invite = 0", "operator", func(t *testing.T, f *restrictedFixture) { f.mayInvite(t, f.op, false) }, http.StatusCreated},
		{"operator with may_invite = 0 and members' cell off", "operator", func(t *testing.T, f *restrictedFixture) {
			f.mayInvite(t, f.op, false)
			f.memberLinks(t)
		}, http.StatusCreated},
		{"owner with a stored brake", "owner", func(t *testing.T, f *restrictedFixture) {
			legacyExec(t, f.srv, "UPDATE principals SET may_invite = 0 WHERE id = ?", f.root.ID)
		}, http.StatusCreated},
		{"operator with both role cells off", "operator", func(t *testing.T, f *restrictedFixture) {
			f.memberLinks(t)
			f.withhold(t, schema.PermMakeMemberLinks)
		}, http.StatusForbidden},
		{"owner with both role cells off", "owner", func(t *testing.T, f *restrictedFixture) {
			f.memberLinks(t)
			f.withhold(t, schema.PermMakeMemberLinks)
		}, http.StatusCreated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
			tt.setup(t, f)
			tok := map[string]string{"member": f.memberTok, "operator": f.opTok, "owner": f.rootTok}[tt.who]
			whoRec := f.do(t, http.MethodGet, "/v1/whoami", tok, "")
			if whoRec.Code != http.StatusOK {
				t.Fatalf("GET whoami = %d %s", whoRec.Code, whoRec.Body)
			}
			who := decodeBody[schema.WhoAmIResponseV1](t, whoRec)
			mayMake := tt.want == http.StatusCreated
			if who.MayInvite != mayMake || slices.Contains(who.Permissions, schema.PermMakeMemberLinks) != mayMake {
				t.Errorf("whoami may_invite=%t, permissions=%v, want effective make_member_links=%t", who.MayInvite, who.Permissions, mayMake)
			}
			rec := f.do(t, "POST", "/v2/invites", tok, link)
			if rec.Code != tt.want {
				t.Fatalf("POST /v2/invites = %d %s, want %d", rec.Code, rec.Body, tt.want)
			}
			if tt.want == http.StatusForbidden {
				if e := decodeBody[schema.Error](t, rec); e.Code != schema.ErrorCodeInviteNotAllowed || e.Permission != schema.PermMakeMemberLinks {
					t.Errorf("refusal = %s, want invite_not_allowed naming make_member_links", rec.Body)
				}
				links, err := f.srv.store.ListMemberLinks(context.Background(), 0)
				if err != nil {
					t.Fatal(err)
				}
				if n, audited := len(links), countAudit(t, f.authFixture, store.AuditInviteCreated); n != 0 || audited != 0 {
					t.Errorf("after refusal, link rows/audited creations = %d/%d, want 0/0", n, audited)
				}
			}
		})
	}
}

// mayInvite sets p's may_invite brake through the administrative route.
func (f *restrictedFixture) mayInvite(t *testing.T, p store.Principal, on bool) {
	t.Helper()
	req := schema.InvitePermissionRequestV1{MayInvite: on}
	if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/invite-permission", p.ID), f.rootTok, inviteJSON(t, req)); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT may_invite=%t: %d %s", on, rec.Code, rec.Body)
	}
}

// Exercise the current link format on an invite-only server. A role change
// suspends a link and its copied code can work again. The individual brake
// closes the link even if the role has already suspended it.
func TestMemberLinkSuspensionAndBrakeOnInviteOnlyServer(t *testing.T) {
	f := newInviteFixture(t, Config{})
	c := f.linkCallers(t)
	setRoleCell := func(on bool) {
		t.Helper()
		status, who := f.whoami(t, f.rootTok)
		if status != http.StatusOK {
			t.Fatalf("owner whoami = %d", status)
		}
		req := schema.PutPermissionsRequestV1{Revision: who.PermissionsRevision, Changes: []schema.PermissionChangeV1{
			{Permission: schema.PermMakeMemberLinks, Role: schema.PermissionRoleMember, Granted: on},
		}}
		if rec := f.send(t, http.MethodPut, "/v1/permissions", f.rootTok, inviteJSON(t, req), ""); rec.Code != http.StatusOK {
			t.Fatalf("PUT make_member_links=%t: %d %s", on, rec.Code, rec.Body)
		}
	}
	setBrake := func(on bool) {
		t.Helper()
		req := schema.InvitePermissionRequestV1{MayInvite: on}
		if rec := f.send(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/invite-permission", c.memberID), f.rootTok, inviteJSON(t, req), ""); rec.Code != http.StatusNoContent {
			t.Fatalf("PUT may_invite=%t: %d %s", on, rec.Code, rec.Body)
		}
	}
	status, who := f.whoami(t, c.member)
	if status != http.StatusOK || !who.MayInvite {
		t.Fatalf("initial member whoami = %d, may_invite=%t", status, who.MayInvite)
	}
	assertErrorBody(t, f.joinAccount(t, "newcomer", ""), http.StatusForbidden, schema.ErrorCodeJoiningClosed)
	request := schema.CreateInviteRequestV2{Kind: schema.InviteKindMember}
	link := f.createMemberLink(t, c.member, request)
	checkLink := func(wantUses int64, closed bool) {
		t.Helper()
		rec := f.send(t, http.MethodGet, "/v2/invites", c.member, "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("list own links = %d %s", rec.Code, rec.Body)
		}
		rows := decodeBody[schema.ListInvitesResponseV2](t, rec).Invites
		if len(rows) != 1 || rows[0].ID != link.Invite.ID || rows[0].Uses != wantUses || (rows[0].ClosedAt != nil) != closed {
			t.Fatalf("listed links = %+v, want link %d with %d uses and closed=%t", rows, link.Invite.ID, wantUses, closed)
		}
	}
	canNoLongerMake := func() {
		t.Helper()
		rec := f.send(t, http.MethodPost, "/v2/invites", c.member, inviteJSON(t, request), "")
		assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeInviteNotAllowed)
		if p := permissionOf(t, rec.Body.Bytes()); p != schema.PermMakeMemberLinks {
			t.Errorf("refusal names %s, want %s", p, schema.PermMakeMemberLinks)
		}
	}

	setRoleCell(false)
	canNoLongerMake() // Same member token, before a fresh whoami read.
	assertErrorBody(t, f.previewV2(t, link.Code), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
	assertErrorBody(t, f.redeem(t, link.Code, "newcomer"), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
	checkLink(0, false)

	setRoleCell(true)
	if rec := f.redeem(t, link.Code, "newcomer"); rec.Code != http.StatusCreated {
		t.Fatalf("redeem resumed link = %d %s", rec.Code, rec.Body)
	}
	checkLink(1, false)

	setRoleCell(false)
	setBrake(false)
	setRoleCell(true)
	canNoLongerMake()
	setBrake(true)
	assertErrorBody(t, f.redeem(t, link.Code, "second-joiner"), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
	checkLink(1, true)
}

// memberLinks turns the members' make_member_links cell off through the real
// PUT.
func (f *restrictedFixture) memberLinks(t *testing.T) {
	t.Helper()
	res := f.putPermissions(t, f.rootTok, schema.PutPermissionsRequestV1{Revision: revisionOf(t, f), Changes: []schema.PermissionChangeV1{
		{Permission: schema.PermMakeMemberLinks, Role: schema.PermissionRoleMember, Granted: false}}})
	if res.code != http.StatusOK {
		t.Fatalf("PUT make_member_links=false: %d %s", res.code, res.body)
	}
}

// TestPersonalPresetApplies: with A4 the safety net lets the personal preset
// through, and it takes link-making away from members at once.
func TestPersonalPresetApplies(t *testing.T) {
	f := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
	f.mayInvite(t, f.member, true)
	if rec := f.do(t, "POST", "/v2/invites", f.memberTok, `{"kind":"member"}`); rec.Code != http.StatusCreated {
		t.Fatalf("a member's link before the preset = %d %s", rec.Code, rec.Body)
	}
	res := f.putPermissions(t, f.rootTok, schema.PutPermissionsRequestV1{Revision: revisionOf(t, f), Preset: schema.PresetPersonal})
	if res.code != http.StatusOK {
		t.Fatalf("PUT preset personal = %d %s, want 200", res.code, res.body)
	}
	if rec := f.do(t, "POST", "/v2/invites", f.memberTok, `{"kind":"member"}`); rec.Code != http.StatusForbidden {
		t.Errorf("a member's link after the preset = %d %s, want 403", rec.Code, rec.Body)
	}
}
