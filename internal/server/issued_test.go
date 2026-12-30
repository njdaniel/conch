package server

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// What an operator issued to others, on demotion, on disable and on the
// owner's revoke-all of it (issue #1024, ADR-014 O13).

func issuedRevokeAllPath(id int64) string {
	return fmt.Sprintf("/v1/principals/%d/issued/revoke-all", id)
}

// seedIssuedByOperator has operator-1 issue a credential to member-1, one
// to itself and a hook for member-2 in channel-a, and the owner a
// credential to member-2 (never listed). It returns the credential issued
// to member-1 (with its token), and the hook.
func seedIssuedByOperator(t *testing.T, f *restrictedFixture) (schema.CredentialV1, string, store.Hook) {
	t.Helper()
	ctx := context.Background()
	opActor := fmt.Sprintf("principal:%d", f.op.ID)
	toMember, tok, err := f.srv.store.CreateCredential(ctx, opActor, f.member.ID, "made by operator-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.srv.store.CreateCredential(ctx, opActor, f.op.ID, "its own", nil); err != nil {
		t.Fatal(err)
	}
	hook, err := f.srv.store.CreateHook(ctx, opActor, "issued-test-hook-"+t.Name(), f.chanA.ID, f.member2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.srv.store.CreateCredential(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.member2.ID, "the owner's", nil); err != nil {
		t.Fatal(err)
	}
	return toMember, tok, hook
}

// wantIssued checks a list is exactly operator-1's credential for member-1
// and its hook for member-2, in that order.
func wantIssued(t *testing.T, got []schema.IssuedByOperatorV1, f *restrictedFixture, cred schema.CredentialV1, hook store.Hook) {
	t.Helper()
	if len(got) != 2 {
		t.Fatalf("issued_to_others = %+v, want operator-1's credential %d and hook %d", got, cred.ID, hook.ID)
	}
	if c := got[0]; c.Kind != schema.IssuedCredential || c.ID != cred.ID || c.PrincipalID != f.member.ID || c.IssuedBy != f.op.ID || !c.IssuedAt.Time().Equal(cred.CreatedAt.Time()) {
		t.Errorf("item 0 = %+v, want credential %d for member-1 by operator-1 at %v", c, cred.ID, cred.CreatedAt)
	}
	if h := got[1]; h.Kind != schema.IssuedHook || h.ID != hook.ID || h.PrincipalID != f.member2.ID || h.IssuedBy != f.op.ID {
		t.Errorf("item 1 = %+v, want hook %d for member-2 by operator-1", h, hook.ID)
	}
}

// Demoting an operator answers with what it issued to others; a promotion,
// an owner-mark change and a demotion with nothing to list answer without
// the field.
func TestSetRoleDemotionListsIssuedToOthers(t *testing.T) {
	f := newRestrictedFixture(t, Config{})
	cred, tok, hook := seedIssuedByOperator(t, f)
	path := fmt.Sprintf("/v1/principals/%d/role", f.op.ID)

	rec := f.do(t, "PUT", path, f.rootTok, `{"role":"member"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("demote = %d %s", rec.Code, rec.Body)
	}
	resp := decodeBody[schema.RoleChangeResponseV1](t, rec)
	if resp.Principal.Role != schema.RoleMember {
		t.Fatalf("principal = %+v, want a member", resp.Principal)
	}
	wantIssued(t, resp.IssuedToOthers, f, cred, hook)
	// Demotion ended none of it.
	if code := f.do(t, "GET", "/v1/whoami", tok, "").Code; code != http.StatusOK {
		t.Errorf("member-1's credential after the demotion = %d, want 200", code)
	}

	// A promotion lists nothing, and neither does setting the mark.
	for _, body := range []string{`{"role":"operator"}`, `{"role":"operator","owner":true}`} {
		rec = f.do(t, "PUT", path, f.rootTok, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", body, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "issued_to_others") {
			t.Errorf("%s answered issued_to_others: %s", body, rec.Body)
		}
	}
	// Now an owner: its issues are never listed, so clearing the mark and
	// demoting answers without the field (the mark revoked nothing of
	// member-1's: the credential is member-1's, not the operator's).
	rec = f.do(t, "PUT", path, f.rootTok, `{"role":"member"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("demote an owner = %d %s", rec.Code, rec.Body)
	}
	// Once a member, operator-1 is no owner, so what it issued is listed
	// again: the demotion reads after the role write.
	resp = decodeBody[schema.RoleChangeResponseV1](t, rec)
	wantIssued(t, resp.IssuedToOthers, f, cred, hook)

	// With everything revoked, a demotion has nothing to list.
	if _, err := f.srv.store.SetRole(context.Background(), fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, f.op.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, "POST", issuedRevokeAllPath(f.op.ID), f.rootTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("revoke-all = %d %s", rec.Code, rec.Body)
	}
	rec = f.do(t, "PUT", path, f.rootTok, `{"role":"member"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "issued_to_others") {
		t.Errorf("a demotion with nothing issued = %d %s, want 200 without the field", rec.Code, rec.Body)
	}
}

// Disabling a principal answers 200 with what it issued to others; a repeat,
// and a disable of someone who issued nothing, answer an empty body.
func TestDisableListsIssuedToOthers(t *testing.T) {
	f := newRestrictedFixture(t, Config{})
	cred, tok, hook := seedIssuedByOperator(t, f)

	rec := f.do(t, "POST", f.disablePath(f.op.ID), f.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body)
	}
	resp := decodeBody[schema.DisablePrincipalResponseV1](t, rec)
	wantIssued(t, resp.IssuedToOthers, f, cred, hook)
	// The operator's own credential is gone with it; member-1's stands.
	if code := f.do(t, "GET", "/v1/whoami", f.opTok, "").Code; code != http.StatusUnauthorized {
		t.Errorf("operator-1's credential after the disable = %d, want 401", code)
	}
	if code := f.do(t, "GET", "/v1/whoami", tok, "").Code; code != http.StatusOK {
		t.Errorf("member-1's credential after the disable = %d, want 200", code)
	}

	// A repeat disables nothing and lists nothing.
	rec = f.do(t, "POST", f.disablePath(f.op.ID), f.rootTok, "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "{}" {
		t.Errorf("a repeat = %d %q, want 200 {}", rec.Code, rec.Body)
	}
	// Someone who issued nothing.
	rec = f.do(t, "POST", f.disablePath(f.member2.ID), f.rootTok, "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "{}" {
		t.Errorf("disable of member-2 = %d %q, want 200 {}", rec.Code, rec.Body)
	}
	// Disabled, the operator's issues are still the owner's to revoke.
	rec = f.do(t, "POST", issuedRevokeAllPath(f.op.ID), f.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke-all after the disable = %d %s", rec.Code, rec.Body)
	}
	if res := decodeBody[schema.RevokeIssuedResponseV1](t, rec); res.CredentialsRevoked != 1 || res.HooksRevoked != 1 {
		t.Errorf("revoke-all = %+v, want 1 and 1", res)
	}
	if code := f.do(t, "GET", "/v1/whoami", tok, "").Code; code != http.StatusUnauthorized {
		t.Errorf("member-1's credential after the revoke-all = %d, want 401", code)
	}
}

// POST /v1/principals/{id}/issued/revoke-all is the owner's alone, refuses
// an owner as {id} and an unknown id, revokes exactly what {id} issued to
// others (sockets included), leaves its own and others' issues, and a
// repeat revokes nothing.
func TestRevokeIssuedRoute(t *testing.T) {
	f := newRestrictedFixture(t, Config{})
	cred, tok, hook := seedIssuedByOperator(t, f)
	ctx := context.Background()

	t.Run("owner only", func(t *testing.T) {
		for _, c := range []struct {
			who string
			tok string
		}{{"operator-1", f.opTok}, {"member-1", f.memberTok}, {"agent-1", f.agTok}} {
			rec := f.do(t, "POST", issuedRevokeAllPath(f.op.ID), c.tok, "")
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s = %d %s, want 403", c.who, rec.Code, rec.Body)
			}
		}
		if code := f.do(t, "POST", issuedRevokeAllPath(f.op.ID), "", "").Code; code != http.StatusUnauthorized {
			t.Errorf("no credential = %d, want 401", code)
		}
		if code := f.do(t, "GET", "/v1/whoami", tok, "").Code; code != http.StatusOK {
			t.Errorf("member-1's credential after the refusals = %d, want 200", code)
		}
	})
	t.Run("an unknown principal", func(t *testing.T) {
		assertErrorBody(t, f.do(t, "POST", issuedRevokeAllPath(999999), f.rootTok, ""), http.StatusNotFound, "principal_not_found")
	})
	t.Run("an owner is protected", func(t *testing.T) {
		assertErrorBody(t, f.do(t, "POST", issuedRevokeAllPath(f.root.ID), f.rootTok, ""), http.StatusForbidden, "forbidden")
		// An operator that is itself an owner, too.
		yes := true
		if _, err := f.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, f.op.ID, store.RoleOperator, &yes); err != nil {
			t.Fatal(err)
		}
		assertErrorBody(t, f.do(t, "POST", issuedRevokeAllPath(f.op.ID), f.rootTok, ""), http.StatusForbidden, "forbidden")
		no := false
		if _, err := f.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, f.op.ID, store.RoleOperator, &no); err != nil {
			t.Fatal(err)
		}
		// The mark revoked operator-1's own credentials (ADR-010 D1), not
		// what it issued; give it a new one for the rest.
		var err error
		if _, f.opTok, err = f.srv.store.CreateCredential(ctx, "system", f.op.ID, "after the mark", nil); err != nil {
			t.Fatal(err)
		}
		if code := f.do(t, "GET", "/v1/whoami", tok, "").Code; code != http.StatusOK {
			t.Errorf("member-1's credential after the refusals = %d, want 200", code)
		}
	})
	t.Run("the owner revokes it all", func(t *testing.T) {
		// member-1 is in channel-b: a socket on operator-1's credential
		// closes with the revocation.
		base := wsTestServer(t, f.srv)
		events := dialEvents(t, base, "/v1/events/ws?channel=channel-b", tok)
		before := countAction(f.audit(t), store.AuditIssuedRevokedAll)

		rec := f.do(t, "POST", issuedRevokeAllPath(f.op.ID), f.rootTok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("revoke-all = %d %s", rec.Code, rec.Body)
		}
		if res := decodeBody[schema.RevokeIssuedResponseV1](t, rec); res.CredentialsRevoked != 1 || res.HooksRevoked != 1 {
			t.Errorf("revoke-all = %+v, want 1 credential and 1 hook", res)
		}
		if ce := events.closed(); ce.Code != websocket.StatusPolicyViolation || ce.Reason != reasonCredentialInvalid {
			t.Errorf("socket close = %+v, want the revoked-credential policy violation", ce)
		}
		if code := f.do(t, "GET", "/v1/whoami", tok, "").Code; code != http.StatusUnauthorized {
			t.Errorf("member-1's credential by operator-1 = %d, want 401", code)
		}
		// operator-1's own credential, and what the owner issued, stand.
		if code := f.do(t, "GET", "/v1/whoami", f.opTok, "").Code; code != http.StatusOK {
			t.Errorf("operator-1's own credential = %d, want 200", code)
		}
		live, err := f.srv.store.ListLiveCredentials(ctx, f.member2.ID)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(live); n != 2 {
			t.Errorf("member-2 holds %d live credentials, want its fixture one and the owner's", n)
		}
		if _, err := f.srv.store.HookByToken(ctx, "issued-test-hook-"+t.Name()); err == nil {
			t.Errorf("the hook still resolves after the revoke")
		}
		audit := f.audit(t)
		if n := countAction(audit, store.AuditIssuedRevokedAll); n != before+1 {
			t.Errorf("issued_revoked_all rows = %d, want %d", n, before+1)
		}
		var revokedCred, revokedHook bool
		for _, e := range audit {
			if e.Actor != fmt.Sprintf("principal:%d", f.root.ID) || !strings.HasSuffix(e.Detail, " reason=issued revoke-all") {
				continue
			}
			switch e.Action {
			case "credential_revoked":
				revokedCred = revokedCred || strings.HasPrefix(e.Detail, fmt.Sprintf("credential=%d ", cred.ID))
			case "hook_revoked":
				revokedHook = revokedHook || strings.HasPrefix(e.Detail, fmt.Sprintf("hook=%d ", hook.ID))
			}
		}
		if !revokedCred || !revokedHook {
			t.Errorf("audit rows for the credential (%v) and the hook (%v), attributed to the owner with the reason", revokedCred, revokedHook)
		}
	})
	t.Run("a repeat revokes nothing", func(t *testing.T) {
		rec := f.do(t, "POST", issuedRevokeAllPath(f.op.ID), f.rootTok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("repeat = %d %s", rec.Code, rec.Body)
		}
		if res := decodeBody[schema.RevokeIssuedResponseV1](t, rec); res.CredentialsRevoked != 0 || res.HooksRevoked != 0 {
			t.Errorf("repeat = %+v, want zeros", res)
		}
	})
}

// TestDisableAndRevokeThroughCredentialChain: what an operator issued includes
// what was made with a credential of theirs, whoever the last hand was (issue
// #3415). quinn makes rita's credential, which rotates itself and makes a
// second one and a webhook in rita's name; disabling quinn lists them, and the
// owner's revoke-all ends them and leaves what is rita's own.
func TestDisableAndRevokeThroughCredentialChain(t *testing.T) {
	d := newDoorFixture(t)
	quinn, rita := d.operator(t, "quinn"), d.operator(t, "rita")
	if _, err := d.srv.store.PutChannelMember(context.Background(), "system", d.approvalCh.ID, rita.ID, 0, nil); err != nil {
		t.Fatal(err)
	}
	_, quinnTok := mustCredential(t, d.authFixture, quinn.ID, nil)
	_, ritaTok := mustCredential(t, d.authFixture, rita.ID, nil)
	_, ownTok := d.issueOver(t, ritaTok, rita.ID)
	hookOver := func(tok string) int64 {
		t.Helper()
		rec := d.do(t, "POST", "/v1/hooks", tok, fmt.Sprintf(`{"channel":%q,"principal":%d}`, d.approvalCh.Name, rita.ID))
		if rec.Code != http.StatusCreated {
			t.Fatalf("make a hook = %d %s", rec.Code, rec.Body)
		}
		return decodeBody[schema.CreateHookResponse](t, rec).ID
	}
	ownHook := hookOver(ritaTok)

	first, tok := d.issueOver(t, quinnTok, rita.ID)
	rec := d.do(t, "POST", fmt.Sprintf("/v1/credentials/%d/rotate", first), tok, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("rotate = %d %s", rec.Code, rec.Body)
	}
	rotated := decodeBody[schema.RotateCredentialResponseV1](t, rec)
	again, againTok := d.issueOver(t, rotated.Token, rita.ID)
	hook := hookOver(rotated.Token)

	rec = d.do(t, "POST", fmt.Sprintf("/v1/principals/%d/disable", quinn.ID), d.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body)
	}
	got := map[string]bool{}
	for _, it := range decodeBody[schema.DisablePrincipalResponseV1](t, rec).IssuedToOthers {
		got[fmt.Sprintf("%s %d", it.Kind, it.ID)] = true
		if it.PrincipalID != rita.ID || it.IssuedBy != quinn.ID {
			t.Errorf("listed %+v; want one for rita, issued by quinn", it)
		}
	}
	want := map[string]bool{fmt.Sprintf("credential %d", rotated.Credential.ID): true, fmt.Sprintf("credential %d", again): true, fmt.Sprintf("hook %d", hook): true}
	if !maps.Equal(got, want) {
		t.Errorf("the disable lists %v, want %v", got, want)
	}
	whoami := func(when string, want int, toks ...string) {
		t.Helper()
		for i, tok := range toks {
			if code := d.do(t, "GET", "/v1/whoami", tok, "").Code; code != want {
				t.Errorf("%s: whoami %d = %d, want %d", when, i, code, want)
			}
		}
	}
	whoami("after the disable", http.StatusOK, rotated.Token, againTok, ritaTok, ownTok)

	rec = d.do(t, "POST", issuedRevokeAllPath(quinn.ID), d.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke-all = %d %s", rec.Code, rec.Body)
	}
	if res := decodeBody[schema.RevokeIssuedResponseV1](t, rec); res.CredentialsRevoked != 2 || res.HooksRevoked != 1 {
		t.Errorf("revoke-all = %+v, want 2 credentials and 1 hook", res)
	}
	whoami("quinn's, after the revoke-all", http.StatusUnauthorized, rotated.Token, againTok)
	whoami("rita's own, after the revoke-all", http.StatusOK, ritaTok, ownTok)
	hooks := decodeBody[schema.ListHooksResponseV1](t, d.do(t, "GET", "/v1/hooks", d.rootTok, "")).Hooks
	for _, h := range hooks {
		if live := h.RevokedAt == nil; live != (h.ID == ownHook) {
			t.Errorf("hook %d live = %v after the revoke-all; want rita's own %d alone", h.ID, live, ownHook)
		}
	}
	if len(hooks) != 2 {
		t.Errorf("hooks = %+v, want 2", hooks)
	}
}

// An owner's credential is never listed and never revoked by the sweep,
// whoever issued it (security review of #1024, NB-1): owner X issues one to
// the owner and one to member-1, X is demoted, and the sweep of X ends
// member-1's while the owner's session survives.
func TestRevokeIssuedSparesOwnerHolders(t *testing.T) {
	f := newRestrictedFixture(t, Config{})
	ctx := context.Background()
	rootActor := fmt.Sprintf("principal:%d", f.root.ID)
	yes := true
	if _, err := f.srv.store.SetRole(ctx, rootActor, f.root.ID, f.op.ID, store.RoleOperator, &yes); err != nil {
		t.Fatal(err)
	}
	opActor := fmt.Sprintf("principal:%d", f.op.ID)
	toRoot, rootTok2, err := f.srv.store.CreateCredential(ctx, opActor, f.root.ID, "x to the owner", nil)
	if err != nil {
		t.Fatal(err)
	}
	toMember, memberTok2, err := f.srv.store.CreateCredential(ctx, opActor, f.member.ID, "x to member-1", nil)
	if err != nil {
		t.Fatal(err)
	}

	rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/role", f.op.ID), f.rootTok, `{"role":"member"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("demote = %d %s", rec.Code, rec.Body)
	}
	resp := decodeBody[schema.RoleChangeResponseV1](t, rec)
	if len(resp.IssuedToOthers) != 1 || resp.IssuedToOthers[0].ID != toMember.ID || resp.IssuedToOthers[0].Kind != schema.IssuedCredential {
		t.Fatalf("demotion listed %+v, want member-1's credential %d alone, never the owner's %d", resp.IssuedToOthers, toMember.ID, toRoot.ID)
	}

	rec = f.do(t, "POST", issuedRevokeAllPath(f.op.ID), rootTok2, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke-all = %d %s", rec.Code, rec.Body)
	}
	if res := decodeBody[schema.RevokeIssuedResponseV1](t, rec); res.CredentialsRevoked != 1 || res.HooksRevoked != 0 {
		t.Errorf("revoke-all = %+v, want member-1's credential alone", res)
	}
	if code := f.do(t, "GET", "/v1/whoami", memberTok2, "").Code; code != http.StatusUnauthorized {
		t.Errorf("member-1's credential by the ex-owner = %d, want 401", code)
	}
	// The owner's session, made by the ex-owner and used for the call,
	// survives it.
	if code := f.do(t, "GET", "/v1/whoami", rootTok2, "").Code; code != http.StatusOK {
		t.Errorf("the owner's credential by the ex-owner = %d, want 200", code)
	}
}

// The PUT that turns act_as_members off still lists what operators issued,
// now from the columns, and the owner's revoke-all per issuer clears it.
func TestPermissionsPutIssuedToOthersFromColumns(t *testing.T) {
	f := newRestrictedFixture(t, Config{})
	cred, _, hook := seedIssuedByOperator(t, f)

	res := f.putPermissions(t, f.rootTok, schema.PutPermissionsRequestV1{Revision: revisionOf(t, f),
		Changes: []schema.PermissionChangeV1{{Permission: schema.PermActAsMembers, Role: schema.PermissionRoleOperator, Granted: false}}})
	if res.code != http.StatusOK {
		t.Fatalf("PUT = %d %s", res.code, res.body)
	}
	wantIssued(t, res.document(t).IssuedToOthers, f, cred, hook)
	if rec := f.do(t, "POST", issuedRevokeAllPath(f.op.ID), f.rootTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("revoke-all = %d %s", rec.Code, rec.Body)
	}
	got, err := f.srv.store.IssuedToOthers(context.Background(), f.srv.now())
	if err != nil || len(got) != 0 {
		t.Errorf("after the revoke-all, IssuedToOthers = %+v, %v; want none", got, err)
	}
}

// TestDisableAndRevokeThroughSignInLinks: what an operator issued includes the
// sign-ins their sign-in links gave, and an open link quinn stands behind
// closes with what else is theirs (issue #3434). rita, another operator, uses
// a credential quinn made for her beside a session of her own; alice and wren
// are members, and what they have from rita, or from alice's own device link,
// stays throughout. So does an invite rita made with quinn's credential, which
// is not covered yet (issue #3556).
func TestDisableAndRevokeThroughSignInLinks(t *testing.T) {
	for _, tt := range []struct {
		name    string
		disable bool
		reason  string
	}{
		{"disable, then revoke-all", true, store.SignInLinkCloseCreatorDisabled},
		{"revoke-all alone", false, store.SignInLinkCloseIssuedRevoked},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			ctx := context.Background()
			operator := func(name string) (int64, string) {
				t.Helper()
				p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, p.ID, store.RoleOperator, nil); err != nil {
					t.Fatal(err)
				}
				_, tok := mustCredential(t, f.authFixture, p.ID, nil)
				return p.ID, tok
			}
			link := func(tok string, target int64) schema.CreateSignInLinkResponseV1 {
				t.Helper()
				rec := f.do(t, "POST", fmt.Sprintf("/v1/principals/%d/sign-in-links", target), tok, `{}`)
				if rec.Code != http.StatusCreated {
					t.Fatalf("make a link = %d %s", rec.Code, rec.Body)
				}
				return decodeBody[schema.CreateSignInLinkResponseV1](t, rec)
			}
			redeem := func(l schema.CreateSignInLinkResponseV1) schema.RedeemSignInLinkResponseV1 {
				t.Helper()
				rec := f.redeemSignInLink(t, l.Code)
				if rec.Code != http.StatusCreated {
					t.Fatalf("redeem = %d %s", rec.Code, rec.Body)
				}
				return decodeBody[schema.RedeemSignInLinkResponseV1](t, rec)
			}
			quinn, quinnTok := operator("quinn")
			rita, ritaTok := operator("rita")
			rec := f.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", rita), quinnTok, `{"label":"for rita"}`)
			if rec.Code != http.StatusCreated {
				t.Fatalf("issue = %d %s", rec.Code, rec.Body)
			}
			forRita := decodeBody[schema.CreateCredentialResponseV1](t, rec)

			byQuinn := redeem(link(quinnTok, f.wren.ID))
			through := redeem(link(forRita.Token, f.alice.ID))
			theirs := []string{byQuinn.Token, through.Token, forRita.Token}
			_, aliceTok := f.provenSession(t, "alice", alicePassword)
			others := []string{ritaTok, f.wrenTok, aliceTok, redeem(f.deviceLink(t, aliceTok, "Phone")).Token, redeem(link(ritaTok, f.wren.ID)).Token}

			direct, chained, ritas := link(quinnTok, f.wren.ID), link(forRita.Token, f.wren.ID), link(ritaTok, f.wren.ID)
			invite := f.createMemberLink(t, forRita.Token, schema.CreateInviteRequestV2{Kind: schema.InviteKindMember})

			whoami := func(when string, want int, toks ...string) {
				t.Helper()
				for i, tok := range toks {
					if code := f.status(t, tok); code != want {
						t.Errorf("%s: whoami %d = %d, want %d", when, i, code, want)
					}
				}
			}
			if tt.disable {
				rec := f.do(t, "POST", f.disablePath(quinn), f.rootTok, "")
				if rec.Code != http.StatusOK {
					t.Fatalf("disable = %d %s", rec.Code, rec.Body)
				}
				got := map[int64]int64{}
				for _, it := range decodeBody[schema.DisablePrincipalResponseV1](t, rec).IssuedToOthers {
					got[it.ID] = it.PrincipalID
					if it.Kind != schema.IssuedCredential || it.IssuedBy != quinn {
						t.Errorf("listed %+v; want a credential issued by quinn", it)
					}
				}
				want := map[int64]int64{byQuinn.Credential.ID: f.wren.ID, through.Credential.ID: f.alice.ID, forRita.Credential.ID: rita}
				if !maps.Equal(got, want) {
					t.Errorf("the disable lists %v, want %v", got, want)
				}
				whoami("after the disable", http.StatusOK, append(theirs, others...)...)
				assertErrorBody(t, f.redeemSignInLink(t, chained.Code), http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid)
			}

			rec = f.do(t, "POST", issuedRevokeAllPath(quinn), f.rootTok, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("revoke-all = %d %s", rec.Code, rec.Body)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != `{"credentials_revoked":3,"hooks_revoked":0}` {
				t.Errorf("revoke-all = %s, want 3 credentials, no hook and no other field", got)
			}
			whoami("quinn's, after the revoke-all", http.StatusUnauthorized, theirs...)
			whoami("the others', after the revoke-all", http.StatusOK, others...)
			for _, l := range []schema.CreateSignInLinkResponseV1{direct, chained} {
				assertErrorBody(t, f.redeemSignInLink(t, l.Code), http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid)
			}
			redeem(ritas)
			if rec := f.previewV2(t, invite.Code); rec.Code != http.StatusOK {
				t.Errorf("preview of the invite rita made = %d %s, want 200", rec.Code, rec.Body)
			}

			var closed []string
			for _, e := range auditRows(t, f.authFixture, store.AuditSignInLinkClosed) {
				closed = append(closed, e.Actor+" "+e.Detail)
			}
			root := fmt.Sprintf("principal:%d", f.root.ID)
			want := []string{
				fmt.Sprintf("%s sign_in_link=%d reason=%s", root, direct.SignInLink.ID, tt.reason),
				fmt.Sprintf("%s sign_in_link=%d reason=%s", root, chained.SignInLink.ID, tt.reason),
			}
			if !slices.Equal(closed, want) {
				t.Errorf("sign_in_link_closed rows = %q, want %q", closed, want)
			}
		})
	}
}
