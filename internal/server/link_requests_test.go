package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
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

// linkFixture is the invite fixture with an ntfy server that keeps every
// notification's title and body, a link-request channel ("link-requests")
// where root (the owner) and rita (an operator, holding manage_members)
// decide, and bea, a member who may not make member links: the member cell
// make_member_links is off.
type linkFixture struct {
	*inviteFixture
	ch      store.Channel
	rita    store.Principal
	ritaTok string
	bea     store.Principal
	beaTok  string
	db      *sql.DB
	mu      sync.Mutex
	pushes  []string // "title\nbody"
}

func newLinkFixture(t *testing.T) *linkFixture {
	t.Helper()
	ctx := context.Background()
	l := &linkFixture{}
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		l.mu.Lock()
		l.pushes = append(l.pushes, r.Header.Get("Title")+"\n"+string(body))
		l.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(ntfy.Close)
	l.inviteFixture = newInviteFixture(t, Config{Ntfy: approvals.NtfyConfig{
		Server: ntfy.URL, ApprovalsTopic: "approvals", UrgentTopic: "urgent", Timeout: time.Second,
	}})
	t.Cleanup(l.srv.approvals.Close)
	var err error
	if l.ch, err = l.srv.store.CreateChannel(ctx, "link-requests"); err != nil {
		t.Fatal(err)
	}
	if l.rita, err = l.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "rita"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", l.root.ID), l.root.ID, l.rita.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	_, l.ritaTok = mustCredential(t, l.authFixture, l.rita.ID, nil)
	yes := true
	for _, id := range []int64{l.root.ID, l.rita.ID} {
		if _, err := l.srv.store.PutChannelMember(ctx, "system", l.ch.ID, id, 0, &yes); err != nil {
			t.Fatal(err)
		}
	}
	if l.bea, err = l.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "bea"); err != nil {
		t.Fatal(err)
	}
	_, l.beaTok = mustCredential(t, l.authFixture, l.bea.ID, nil)
	// A member's may_invite starts off (the brake); bea's is on, so what
	// withholds make_member_links from her is the member cell alone.
	if _, err := l.srv.store.SetMayInvite(ctx, fmt.Sprintf("principal:%d", l.root.ID), l.bea.ID, true); err != nil {
		t.Fatal(err)
	}
	l.setMemberLinksCell(t, false)
	path, ok := testDBPaths.Load(l.srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	if l.db, err = sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.db.Close() })
	// Root names the channel over REST, as an owner would.
	rec := l.send(t, "PUT", "/v1/join/settings", l.rootTok, fmt.Sprintf(`{"link_request_channel_id":%d}`, l.ch.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("name the link-request channel = %d %s", rec.Code, rec.Body)
	}
	if got := decodeBody[schema.JoinSettingsResponseV1](t, rec).Settings.LinkRequestChannelID; got == nil || *got != l.ch.ID {
		t.Fatalf("join settings name channel %v, want %d", got, l.ch.ID)
	}
	return l
}

// setMemberLinksCell grants or takes make_member_links from the member
// role, as the owner.
func (l *linkFixture) setMemberLinksCell(t *testing.T, granted bool) {
	t.Helper()
	l.setCell(t, schema.PermissionRoleMember, schema.PermMakeMemberLinks, granted)
}

func (l *linkFixture) setCell(t *testing.T, role schema.PermissionRole, perm schema.Permission, granted bool) {
	t.Helper()
	ctx := context.Background()
	doc, err := l.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: []schema.PermissionChangeV1{{Permission: perm, Role: role, Granted: granted}}}
	if _, err := l.srv.store.PutPermissions(ctx, fmt.Sprintf("principal:%d", l.root.ID), l.root.ID, req, time.Now()); err != nil {
		t.Fatalf("set %s %s=%v: %v", role, perm, granted, err)
	}
}

func (l *linkFixture) waitPushes(t *testing.T, want int, what string) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		l.mu.Lock()
		n := len(l.pushes)
		out := append([]string(nil), l.pushes...)
		l.mu.Unlock()
		if n >= want {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was never notified (got %d, want %d)", what, n, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// request asks for a link as tok and returns the answer.
func (l *linkFixture) request(t *testing.T, tok, body string) *httptest.ResponseRecorder {
	t.Helper()
	return l.send(t, "POST", "/v2/invites/requests", tok, body, "")
}

// mustRequest asks as bea and returns the request.
func (l *linkFixture) mustRequest(t *testing.T) schema.MemberLinkRequestV1 {
	t.Helper()
	rec := l.request(t, l.beaTok, `{"note":"for my brother"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("request = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.MemberLinkRequestV1](t, rec)
}

func (l *linkFixture) decide(t *testing.T, tok string, approvalID int64, option string) *httptest.ResponseRecorder {
	t.Helper()
	return l.send(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", approvalID), tok,
		fmt.Sprintf(`{"option_id":%q,"reason":"ok"}`, option), "")
}

func (l *linkFixture) claim(t *testing.T, tok string, requestID int64) *httptest.ResponseRecorder {
	t.Helper()
	return l.send(t, "POST", fmt.Sprintf("/v2/invites/requests/%d/claim", requestID), tok, "", "")
}

// approvedClaim has bea ask, rita approve and bea claim, and returns the
// claim's answer.
func (l *linkFixture) approvedClaim(t *testing.T) schema.ClaimMemberLinkRequestResponseV1 {
	t.Helper()
	req := l.mustRequest(t)
	if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
		t.Fatalf("rita's approval = %d %s", rec.Code, rec.Body)
	}
	rec := l.claim(t, l.beaTok, req.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.ClaimMemberLinkRequestResponseV1](t, rec)
}

func (l *linkFixture) preview(t *testing.T, code string) *httptest.ResponseRecorder {
	t.Helper()
	return l.send(t, "POST", "/v2/invites/preview", "", inviteJSON(t, schema.InvitePreviewRequestV1{Code: code}), "")
}

func (l *linkFixture) redeem(t *testing.T, code, name string) *httptest.ResponseRecorder {
	t.Helper()
	return l.send(t, "POST", "/v2/invites/redeem", "", inviteJSON(t, schema.RedeemInviteRequestV2{Code: code, Name: name, Password: testJoinPassword}), "")
}

// TestMemberLinkRequestFullChain is the rule 3 chain for member link
// requests (issue #2949, permissions-v2 §3.2, §3.9): bea, who may not make
// member links, asks; the approval is raised in the link-request channel
// and notified; the requester, a decider without manage_members and an
// act-as credential from a lesser issuer are refused; rita, holding
// manage_members, approves; bea claims once and a second claim is refused;
// the link previews and redeems, made by bea and approved by rita; and the
// trail is in order. The code appears in the claim's answer only: not in
// the approval, a notification or the audit log.
func TestMemberLinkRequestFullChain(t *testing.T) {
	ctx := context.Background()
	l := newLinkFixture(t)

	// Request and notify.
	req := l.mustRequest(t)
	if req.State != schema.MemberLinkRequestPending || req.RequesterID != l.bea.ID || req.ChannelID != l.ch.ID ||
		req.MaxUses != schema.MaxMemberLinkRequestUses || req.ExpiresInSeconds != schema.MaxMemberLinkRequestExpirySeconds || req.RequesterBraked {
		t.Fatalf("request = %+v", req)
	}
	pushes := l.waitPushes(t, 1, "the request")
	if !strings.Contains(pushes[0], `"bea"`) || !strings.Contains(pushes[0], "for my brother") {
		t.Errorf("the request's notification = %q; want the requester and her note", pushes[0])
	}

	// The negative arms on the decision.
	yes := true
	// The requester decides: she is refused as a self-decision.
	if _, err := l.srv.store.PutChannelMember(ctx, "system", l.ch.ID, l.bea.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	rec := l.decide(t, l.beaTok, req.ApprovalID, store.MemberLinkRequestApproveOption)
	assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if !strings.Contains(rec.Body.String(), "you requested this approval") {
		t.Errorf("the requester's decision = %s; want the self-decision refusal", rec.Body)
	}
	// A decider without manage_members: carl, a member with can_decide
	// (added after the channel was named; the gate, not the naming check,
	// refuses him).
	carl, err := l.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "carl")
	if err != nil {
		t.Fatal(err)
	}
	_, carlTok := mustCredential(t, l.authFixture, carl.ID, nil)
	if _, err := l.srv.store.PutChannelMember(ctx, "system", l.ch.ID, carl.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	rec = l.decide(t, carlTok, req.ApprovalID, store.MemberLinkRequestApproveOption)
	assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if !strings.Contains(rec.Body.String(), "holds its permission") {
		t.Errorf("carl's decision = %s; want the missing-permission refusal", rec.Body)
	}
	// An act-as decider: rita deciding with a credential quinn, then an
	// operator, made for her.
	quinn, err := l.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "quinn")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", l.root.ID), l.root.ID, quinn.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	_, actAsTok, err := l.srv.store.CreateCredential(ctx, fmt.Sprintf("principal:%d", quinn.ID), l.rita.ID, "made by quinn", nil)
	if err != nil {
		t.Fatal(err)
	}
	// quinn is then made a member: the credential's issuer no longer
	// holds manage_members, so it cannot carry rita's decision.
	if _, err := l.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", l.root.ID), l.root.ID, quinn.ID, store.RoleMember, nil); err != nil {
		t.Fatal(err)
	}
	assertErrorBody(t, l.decide(t, actAsTok, req.ApprovalID, store.MemberLinkRequestApproveOption), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	// Nothing is claimable while it is undecided.
	assertErrorBody(t, l.claim(t, l.beaTok, req.ID), http.StatusConflict, schema.ErrorCodeApprovalNotApproved)
	if a, err := l.srv.store.ApprovalByID(ctx, req.ApprovalID); err != nil || a.State != schema.ApprovalStatePending {
		t.Fatalf("after the refused decisions, approval = %+v, %v; want pending", a, err)
	}

	// Resolve: rita, holding manage_members, approves with her own credential.
	if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
		t.Fatalf("rita's approval = %d %s", rec.Code, rec.Body)
	}
	l.waitPushes(t, 2, "the resolution")

	// Someone else's claim reads as no request; bea claims once.
	assertErrorBody(t, l.claim(t, carlTok, req.ID), http.StatusNotFound, schema.ErrorCodeLinkRequestNotFound)
	rec = l.claim(t, l.beaTok, req.ID)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("claim = %d %s (Cache-Control %q)", rec.Code, rec.Body, rec.Header().Get("Cache-Control"))
	}
	got := decodeBody[schema.ClaimMemberLinkRequestResponseV1](t, rec)
	if err := schema.ValidateInviteCode(got.Code); err != nil {
		t.Fatalf("claim code: %v", err)
	}
	inv := got.Invite
	if inv.CreatedBy != l.bea.ID || inv.ApprovedBy == nil || *inv.ApprovedBy != l.rita.ID || inv.RequestID == nil || *inv.RequestID != req.ID ||
		inv.MaxUses == nil || *inv.MaxUses != schema.MaxMemberLinkRequestUses || inv.ExpiresAt == nil || len(inv.LandingChannels) != 0 {
		t.Fatalf("minted link = %+v", inv)
	}
	if limit := l.srv.now().Add(time.Duration(schema.MaxMemberLinkRequestExpirySeconds) * time.Second); inv.ExpiresAt.Time().After(limit) {
		t.Errorf("the link expires %s, past the 7-day clamp %s", inv.ExpiresAt.Time(), limit)
	}
	if got.Request.State != schema.MemberLinkRequestClaimed || got.Request.InviteID == nil || *got.Request.InviteID != inv.ID {
		t.Errorf("claimed request = %+v", got.Request)
	}
	// A second claim is refused.
	assertErrorBody(t, l.claim(t, l.beaTok, req.ID), http.StatusConflict, schema.ErrorCodeApprovalAlreadyRun)

	// Redemption.
	rec = l.preview(t, got.Code)
	if rec.Code != http.StatusOK || decodeBody[schema.InvitePreviewV2](t, rec).Inviter != "bea" {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body)
	}
	if rec := l.redeem(t, got.Code, "dora"); rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("redeem = %d %s", rec.Code, rec.Body)
	}
	var invitedBy, inviteID int64
	if err := l.db.QueryRow("SELECT invited_by, invite_id FROM principals WHERE name = 'dora'").Scan(&invitedBy, &inviteID); err != nil ||
		invitedBy != l.bea.ID || inviteID != inv.ID {
		t.Fatalf("joiner invited by %d through %d (%v); want bea (%d) through %d", invitedBy, inviteID, err, l.bea.ID, inv.ID)
	}

	// Audit: the chain on the approval, in order.
	var chain []string
	for _, e := range l.audit(t) {
		if e.Subject != fmt.Sprintf("approval:%d", req.ApprovalID) {
			continue
		}
		switch e.Action {
		case store.AuditApprovalCreated, schema.AuditActionLinkRequested, store.AuditDecisionCast, store.AuditApprovalResolved, schema.AuditActionLinkRequestClaimed:
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	want := []string{
		store.AuditApprovalCreated + fmt.Sprintf(" principal:%d", l.bea.ID),
		schema.AuditActionLinkRequested + fmt.Sprintf(" principal:%d", l.bea.ID),
		store.AuditDecisionCast + fmt.Sprintf(" principal:%d", l.rita.ID),
		store.AuditApprovalResolved + " system",
		schema.AuditActionLinkRequestClaimed + fmt.Sprintf(" principal:%d", l.bea.ID),
	}
	if strings.Join(chain, "|") != strings.Join(want, "|") {
		t.Errorf("audit chain = %q, want %q", chain, want)
	}
	if rows := auditRows(t, l.authFixture, store.AuditInviteRedeemed); len(rows) != 1 {
		t.Errorf("invite_redeemed rows = %d, want 1", len(rows))
	}

	// The code, or its hash, is in none of the approval, the notifications
	// or the audit log.
	hash := store.HashInviteCode(got.Code)
	secretFree := func(where, text string) {
		t.Helper()
		if strings.Contains(text, got.Code) || strings.Contains(text, hash) || strings.Contains(text, strings.TrimPrefix(got.Code, "conch_inv_")) {
			t.Errorf("the code appears in %s: %q", where, text)
		}
	}
	a := l.send(t, "GET", fmt.Sprintf("/v1/approvals/%d", req.ApprovalID), l.rootTok, "", "")
	if a.Code != http.StatusOK {
		t.Fatalf("read approval = %d %s", a.Code, a.Body)
	}
	secretFree("the approval", a.Body.String())
	for i, p := range l.waitPushes(t, 2, "the notifications") {
		secretFree(fmt.Sprintf("notification %d", i), p)
	}
	for _, e := range l.audit(t) {
		secretFree("audit row "+e.Action, e.Actor+" "+e.Subject+" "+e.Detail)
	}
	list := l.send(t, "GET", "/v2/invites/requests", l.rootTok, "", "")
	secretFree("the request list", list.Body.String())
}

// The authority behind a requested link is the approver's (§3.2): when the
// approver loses manage_members before redemption, preview and redemption
// refuse the link; when it comes back, the link works again. And a
// requester braked after the claim has the link closed for good.
func TestMemberLinkRequestLinkStandsOnTheApprover(t *testing.T) {
	t.Run("the approver loses manage_members before redemption", func(t *testing.T) {
		l := newLinkFixture(t)
		got := l.approvedClaim(t)
		l.setCell(t, schema.PermissionRoleOperator, schema.PermActAsMembers, false)
		l.setCell(t, schema.PermissionRoleOperator, schema.PermManageMembers, false)
		assertErrorBody(t, l.preview(t, got.Code), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
		if rec := l.redeem(t, got.Code, "erin"); rec.Code == http.StatusOK || rec.Code == http.StatusCreated {
			t.Fatalf("redeem with the approver's authority gone = %d %s; want refused", rec.Code, rec.Body)
		}
		var n int
		if err := l.db.QueryRow("SELECT COUNT(*) FROM principals WHERE name = 'erin'").Scan(&n); err != nil || n != 0 {
			t.Fatalf("joiners named erin = %d, %v; want none", n, err)
		}
		l.setCell(t, schema.PermissionRoleOperator, schema.PermManageMembers, true)
		if rec := l.preview(t, got.Code); rec.Code != http.StatusOK {
			t.Errorf("preview with the authority back = %d %s; want 200", rec.Code, rec.Body)
		}
	})
	t.Run("the approver loses manage_members before the claim", func(t *testing.T) {
		l := newLinkFixture(t)
		req := l.mustRequest(t)
		if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
			t.Fatalf("approve = %d %s", rec.Code, rec.Body)
		}
		l.setCell(t, schema.PermissionRoleOperator, schema.PermActAsMembers, false)
		l.setCell(t, schema.PermissionRoleOperator, schema.PermManageMembers, false)
		assertErrorBody(t, l.claim(t, l.beaTok, req.ID), http.StatusForbidden, schema.ErrorCodeInviteNotAllowed)
		// Nothing was claimed: with the authority back the claim runs.
		l.setCell(t, schema.PermissionRoleOperator, schema.PermManageMembers, true)
		if rec := l.claim(t, l.beaTok, req.ID); rec.Code != http.StatusOK {
			t.Errorf("claim with the authority back = %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("the requester is braked after the claim", func(t *testing.T) {
		l := newLinkFixture(t)
		got := l.approvedClaim(t)
		rec := l.send(t, "PUT", fmt.Sprintf("/v1/principals/%d/invite-permission", l.bea.ID), l.rootTok, `{"may_invite":false}`, "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("brake = %d %s", rec.Code, rec.Body)
		}
		assertErrorBody(t, l.preview(t, got.Code), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
		var closed sql.NullInt64
		if err := l.db.QueryRow("SELECT closed_at FROM invites WHERE id = ?", got.Invite.ID).Scan(&closed); err != nil || !closed.Valid {
			t.Fatalf("the link's closed_at = %v, %v; want closed", closed, err)
		}
	})
	t.Run("the requester is braked between approval and claim", func(t *testing.T) {
		l := newLinkFixture(t)
		req := l.mustRequest(t)
		if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
			t.Fatalf("approve = %d %s", rec.Code, rec.Body)
		}
		if _, err := l.srv.store.SetMayInvite(context.Background(), fmt.Sprintf("principal:%d", l.root.ID), l.bea.ID, false); err != nil {
			t.Fatal(err)
		}
		assertErrorBody(t, l.claim(t, l.beaTok, req.ID), http.StatusForbidden, schema.ErrorCodeInviteNotAllowed)
	})
	t.Run("a refused request claims nothing", func(t *testing.T) {
		l := newLinkFixture(t)
		req := l.mustRequest(t)
		if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestRefuseOption); rec.Code != http.StatusOK {
			t.Fatalf("refuse = %d %s", rec.Code, rec.Body)
		}
		assertErrorBody(t, l.claim(t, l.beaTok, req.ID), http.StatusConflict, schema.ErrorCodeApprovalNotApproved)
	})
	t.Run("the claim window passes", func(t *testing.T) {
		l := newLinkFixture(t)
		req := l.mustRequest(t)
		if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
			t.Fatalf("approve = %d %s", rec.Code, rec.Body)
		}
		l.advance(store.MemberLinkRequestClaimWindow + time.Minute)
		assertErrorBody(t, l.claim(t, l.beaTok, req.ID), http.StatusConflict, schema.ErrorCodeApprovalRunWindowPassed)
	})
}

// The downgrade expectation (§9 B2): an older conchd reads no approved_by,
// so it judges a claimed link by its maker's make_member_links, which the
// requester lacks, and refuses it. The same rule runs here for a link whose
// approved_by is gone, which is what an older binary sees.
func TestMemberLinkRequestDowngradeFailsClosed(t *testing.T) {
	l := newLinkFixture(t)
	got := l.approvedClaim(t)
	if rec := l.preview(t, got.Code); rec.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body)
	}
	if _, err := l.db.Exec("UPDATE invites SET approved_by = NULL, request_id = NULL WHERE id = ?", got.Invite.ID); err != nil {
		t.Fatal(err)
	}
	assertErrorBody(t, l.preview(t, got.Code), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
}

// A braked requester (may_invite = 0) may ask, and the decider sees the
// brake first: the approval card, its notification and the request listing
// name who turned it off and when.
func TestMemberLinkRequestBrakedRequester(t *testing.T) {
	l := newLinkFixture(t)
	l.setMemberLinksCell(t, true)
	if rec := l.send(t, "PUT", fmt.Sprintf("/v1/principals/%d/invite-permission", l.bea.ID), l.rootTok, `{"may_invite":false}`, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("brake = %d %s", rec.Code, rec.Body)
	}
	req := l.mustRequest(t)
	today := time.Now().UTC().Format("2006-01-02")
	sentence := "Their invite permission was turned off by root on " + today + "."
	// The requester learns that she is braked and when, never by whom
	// (the 201 and her own list); a holder of manage_members sees who.
	if !req.RequesterBraked || req.BrakedBy != 0 || req.BrakedByName != "" || req.BrakedAt == nil {
		t.Fatalf("request = %+v; want the brake and its time, without the operator", req)
	}
	if raw := l.send(t, "GET", "/v2/invites/requests", l.beaTok, "", "").Body.String(); strings.Contains(raw, "braked_by") ||
		!strings.Contains(raw, `"requester_braked":true`) {
		t.Errorf("bea's own list = %s; want requester_braked and no braked_by", raw)
	}
	a, err := l.srv.store.ApprovalByID(context.Background(), req.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.Body, sentence) || !strings.Contains(a.Title, "invite permission turned off") {
		t.Errorf("approval title %q, body %q; want the brake first", a.Title, a.Body)
	}
	if p := l.waitPushes(t, 1, "the request"); !strings.Contains(p[0], sentence) {
		t.Errorf("notification = %q; want %q", p[0], sentence)
	}
	list := decodeBody[schema.MemberLinkRequestListV1](t, l.send(t, "GET", "/v2/invites/requests", l.rootTok, "", ""))
	if len(list.Requests) != 1 || !list.Requests[0].RequesterBraked || list.Requests[0].BrakedBy != l.root.ID ||
		list.Requests[0].BrakedByName != "root" || !list.RequestsOn {
		t.Errorf("root's list = %+v", list)
	}
}

// syncClock sets the fixture's clock to the wall clock: SetMayInvite
// stamps its audit row with the wall clock, and a request's created_at is
// the fixture's, so a test that orders the two keeps them on one clock. The
// pause keeps the two events in different milliseconds.
func (l *linkFixture) syncClock() {
	time.Sleep(3 * time.Millisecond)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clock = time.Now()
}

// brake turns bea's invite permission off (on is false) or on, as root.
func (l *linkFixture) brake(t *testing.T, on bool) {
	t.Helper()
	if _, err := l.srv.store.SetMayInvite(context.Background(), fmt.Sprintf("principal:%d", l.root.ID), l.bea.ID, !on); err != nil {
		t.Fatal(err)
	}
}

// A brake the decider was shown stands at the claim; a fresh one does not:
// a braked requester whose brake was lifted and set again after she asked
// cannot claim.
func TestMemberLinkRequestFreshBrake(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rebrake bool
		want    int
	}{
		{name: "the brake the decider saw", want: http.StatusOK},
		{name: "lifted and set again after asking", rebrake: true, want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLinkFixture(t)
			l.setMemberLinksCell(t, true)
			l.brake(t, true)
			l.syncClock()
			req := l.mustRequest(t)
			if !req.RequesterBraked {
				t.Fatalf("request = %+v; want braked", req)
			}
			if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
				t.Fatalf("approve = %d %s", rec.Code, rec.Body)
			}
			if tc.rebrake {
				time.Sleep(3 * time.Millisecond)
				l.brake(t, false)
				l.brake(t, true)
			}
			rec := l.claim(t, l.beaTok, req.ID)
			if tc.want == http.StatusOK {
				if rec.Code != http.StatusOK {
					t.Fatalf("claim = %d %s; want 200", rec.Code, rec.Body)
				}
				return
			}
			assertErrorBody(t, rec, tc.want, schema.ErrorCodeInviteNotAllowed)
			var n int
			if err := l.db.QueryRow("SELECT COUNT(*) FROM invites WHERE request_id = ?", req.ID).Scan(&n); err != nil || n != 0 {
				t.Errorf("links minted = %d, %v; want none", n, err)
			}
		})
	}
}

// A request is a post in the link-request channel: someone banned from it
// is refused, and no approval is raised.
func TestMemberLinkRequestBannedRequester(t *testing.T) {
	l := newLinkFixture(t)
	if _, err := l.srv.store.BanChannelMember(context.Background(), fmt.Sprintf("principal:%d", l.root.ID), l.ch.ID, l.bea.ID, l.root.ID); err != nil {
		t.Fatal(err)
	}
	assertErrorBody(t, l.request(t, l.beaTok, `{"note":"let me in"}`), http.StatusForbidden, schema.ErrorCodeInviteNotAllowed)
	var n int
	if err := l.db.QueryRow("SELECT COUNT(*) FROM member_link_requests").Scan(&n); err != nil || n != 0 {
		t.Errorf("requests = %d, %v; want none", n, err)
	}
	if err := l.db.QueryRow("SELECT COUNT(*) FROM approvals").Scan(&n); err != nil || n != 0 {
		t.Errorf("approvals = %d, %v; want none", n, err)
	}
}

// Two claims of one approved request race: the claim's transaction marks
// the row claimed, so exactly one succeeds and exactly one link exists.
func TestMemberLinkRequestConcurrentClaims(t *testing.T) {
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			l := newLinkFixture(t)
			req := l.mustRequest(t)
			if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
				t.Fatalf("approve = %d %s", rec.Code, rec.Body)
			}
			var wg sync.WaitGroup
			codes := make([]int, 2)
			bodies := make([]string, 2)
			for g := range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					req := httptest.NewRequest("POST", fmt.Sprintf("/v2/invites/requests/%d/claim", req.ID), nil)
					req.Header.Set("Authorization", "Bearer "+l.beaTok)
					rec := httptest.NewRecorder()
					l.srv.Handler().ServeHTTP(rec, req)
					codes[g], bodies[g] = rec.Code, rec.Body.String()
				}()
			}
			wg.Wait()
			won := 0
			for g := range 2 {
				switch {
				case codes[g] == http.StatusOK:
					won++
				case codes[g] != http.StatusConflict || !strings.Contains(bodies[g], schema.ErrorCodeApprovalAlreadyRun):
					t.Errorf("claim %d = %d %s; want 200 or 409 %s", g, codes[g], bodies[g], schema.ErrorCodeApprovalAlreadyRun)
				}
			}
			if won != 1 {
				t.Errorf("%d claims succeeded (%v), want exactly 1", won, codes)
			}
			var n int
			if err := l.db.QueryRow("SELECT COUNT(*) FROM invites WHERE request_id = ?", req.ID).Scan(&n); err != nil || n != 1 {
				t.Errorf("links minted = %d, %v; want 1", n, err)
			}
		})
	}
}

// Who may ask, and how often: requests off with no channel; a holder of
// make_member_links (an owner too) is told to make the link; an agent is
// refused; one open request at a time; five a day.
func TestMemberLinkRequestLimits(t *testing.T) {
	t.Run("who may ask", func(t *testing.T) {
		l := newLinkFixture(t)
		assertErrorBody(t, l.request(t, l.rootTok, `{}`), http.StatusConflict, schema.ErrorCodeLinkRequestNotNeeded)
		l.setMemberLinksCell(t, true)
		assertErrorBody(t, l.request(t, l.beaTok, `{}`), http.StatusConflict, schema.ErrorCodeLinkRequestNotNeeded)
		l.setMemberLinksCell(t, false)
		if rec := l.request(t, l.botTok, `{}`); rec.Code != http.StatusForbidden {
			t.Errorf("an agent's request = %d %s; want 403", rec.Code, rec.Body)
		}
		assertErrorBody(t, l.request(t, l.beaTok, `{"max_uses":6}`), http.StatusBadRequest, "invalid_request")
		assertErrorBody(t, l.request(t, l.beaTok, `{"landing_channels":["general"]}`), http.StatusBadRequest, "invalid_request")
		rec := l.send(t, "PUT", "/v1/join/settings", l.rootTok, `{"link_request_channel_id":0}`, "")
		if rec.Code != http.StatusOK || decodeBody[schema.JoinSettingsResponseV1](t, rec).Settings.LinkRequestChannelID != nil {
			t.Fatalf("clear the channel = %d %s", rec.Code, rec.Body)
		}
		assertErrorBody(t, l.request(t, l.beaTok, `{}`), http.StatusConflict, schema.ErrorCodeLinkRequestsOff)
		if list := decodeBody[schema.MemberLinkRequestListV1](t, l.send(t, "GET", "/v2/invites/requests", l.beaTok, "", "")); list.RequestsOn || len(list.Requests) != 0 {
			t.Errorf("bea's list = %+v; want requests off and none", list)
		}
	})
	t.Run("one open at a time, five a day", func(t *testing.T) {
		l := newLinkFixture(t)
		for i := range schema.MaxMemberLinkRequestsPerDay {
			req := l.mustRequest(t)
			assertErrorBody(t, l.request(t, l.beaTok, `{}`), http.StatusConflict, schema.ErrorCodeLinkRequestOpen)
			// Approved and unclaimed is still open; refused is not.
			option := store.MemberLinkRequestRefuseOption
			if i == 0 {
				option = store.MemberLinkRequestApproveOption
			}
			if rec := l.decide(t, l.ritaTok, req.ApprovalID, option); rec.Code != http.StatusOK {
				t.Fatalf("decide = %d %s", rec.Code, rec.Body)
			}
			if i == 0 {
				assertErrorBody(t, l.request(t, l.beaTok, `{}`), http.StatusConflict, schema.ErrorCodeLinkRequestOpen)
				if rec := l.claim(t, l.beaTok, req.ID); rec.Code != http.StatusOK {
					t.Fatalf("claim = %d %s", rec.Code, rec.Body)
				}
			}
		}
		rec := l.request(t, l.beaTok, `{}`)
		assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeLinkRequestOpen)
		if !strings.Contains(rec.Body.String(), "24 hours") {
			t.Errorf("sixth request = %s; want the daily limit", rec.Body)
		}
		// Each request is the requester's own: bea sees hers, carl none.
		list := decodeBody[schema.MemberLinkRequestListV1](t, l.send(t, "GET", "/v2/invites/requests", l.beaTok, "", ""))
		if len(list.Requests) != schema.MaxMemberLinkRequestsPerDay || list.Requests[len(list.Requests)-1].State != schema.MemberLinkRequestClaimed {
			t.Errorf("bea's list = %+v", list)
		}
		if list := decodeBody[schema.MemberLinkRequestListV1](t, l.send(t, "GET", "/v2/invites/requests", l.aliceTok, "", "")); len(list.Requests) != 0 {
			t.Errorf("alice sees %d requests, want 0", len(list.Requests))
		}
	})
}

// Naming the link-request channel is refused while a member who may decide
// there lacks manage_members (the #2307 check), and a channel the writer
// cannot see reads as one that does not exist.
func TestLinkRequestChannelNaming(t *testing.T) {
	ctx := context.Background()
	l := newLinkFixture(t)
	other, err := l.srv.store.CreateChannel(ctx, "deciders")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := l.srv.store.PutChannelMember(ctx, "system", other.ID, l.alice.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	name := func(id int64) *httptest.ResponseRecorder {
		return l.send(t, "PUT", "/v1/join/settings", l.rootTok, fmt.Sprintf(`{"link_request_channel_id":%d}`, id), "")
	}
	rec := name(other.ID)
	assertErrorBody(t, rec, http.StatusConflict, "decider_lacks_manage_members")
	if !strings.Contains(rec.Body.String(), "alice") {
		t.Errorf("refusal = %s; want alice named", rec.Body)
	}
	set, _, err := l.srv.store.JoinSettings(ctx)
	if err != nil || set.LinkRequestChannelID == nil || *set.LinkRequestChannelID != l.ch.ID {
		t.Fatalf("after the refusal the channel is %v, %v; want unchanged", set.LinkRequestChannelID, err)
	}
	// alice's can_decide goes: the channel can be named, and it is audited.
	no := false
	if _, err := l.srv.store.PutChannelMember(ctx, "system", other.ID, l.alice.ID, 0, &no); err != nil {
		t.Fatal(err)
	}
	if rec := name(other.ID); rec.Code != http.StatusOK {
		t.Fatalf("name = %d %s", rec.Code, rec.Body)
	}
	rows := auditRows(t, l.authFixture, schema.AuditActionLinkRequestChannelSet)
	if len(rows) != 2 || rows[1].Detail != fmt.Sprintf("channel=%d->%d", l.ch.ID, other.ID) {
		t.Errorf("link_request_channel_set rows = %+v", rows)
	}
	assertErrorBody(t, name(999999), http.StatusBadRequest, "invalid_request")
}

// The naming check and a decider's loss of manage_members race. The
// transactions serialize, so a naming either sees the loss and is refused,
// or commits first; and either way the gate refuses that decider at
// decision time, so no ordering lets a non-holder approve.
func TestLinkRequestChannelNamingRace(t *testing.T) {
	ctx := context.Background()
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			l := newLinkFixture(t)
			ch, err := l.srv.store.CreateChannel(ctx, fmt.Sprintf("race-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			yes := true
			if _, err := l.srv.store.PutChannelMember(ctx, "system", ch.ID, l.rita.ID, 0, &yes); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			var nameErr, demoteErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, nameErr = l.srv.store.PutJoinSettings(ctx, fmt.Sprintf("principal:%d", l.root.ID), l.root.ID,
					schema.PutJoinSettingsRequestV1{LinkRequestChannelID: &ch.ID})
			}()
			go func() {
				defer wg.Done()
				_, demoteErr = l.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", l.root.ID), l.root.ID, l.rita.ID, store.RoleMember, nil)
			}()
			wg.Wait()
			if demoteErr != nil {
				t.Fatalf("demote: %v", demoteErr)
			}
			var setAt, demotedAt int64
			for _, e := range l.audit(t) {
				switch {
				case e.Action == schema.AuditActionLinkRequestChannelSet && strings.HasSuffix(e.Detail, fmt.Sprintf("->%d", ch.ID)):
					setAt = e.ID
				case e.Action == store.AuditPrincipalRoleChanged && e.Subject == fmt.Sprintf("principal:%d", l.rita.ID):
					demotedAt = e.ID
				}
			}
			switch {
			case nameErr != nil:
				var lacking *store.DeciderLacksManageMembersError
				if !errors.As(nameErr, &lacking) || setAt != 0 {
					t.Fatalf("naming refused with %v (set row %d); want the decider refusal and no row", nameErr, setAt)
				}
			case setAt == 0 || demotedAt == 0 || setAt > demotedAt:
				t.Fatalf("named (row %d) after rita lost manage_members (row %d): the check read a stale decider", setAt, demotedAt)
			default:
				// Named first: rita, now without manage_members, is refused
				// by the gate.
				req := l.mustRequest(t)
				assertErrorBody(t, l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
			}
		})
	}
}
