package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #2286 (Permissions V2, design 03 section 3.6): act-as is meant to let
// an operator act as a member, never to reach grants the operator lacks. An
// AI administrator's manifest Permissions are such grants. These tests drive
// the whole chain over HTTP: mint or rotate, then the admin door.

// actAsFixture is a door fixture whose AI administrator holds read_audit_log,
// plus op, a non-owner operator who holds act_as_members but not
// read_audit_log (the default operator column).
type actAsFixture struct {
	*doorFixture
	op    store.Principal
	opTok string
}

func newActAsFixture(t *testing.T, perms ...schema.Permission) *actAsFixture {
	t.Helper()
	ctx := context.Background()
	f := &actAsFixture{doorFixture: newDoorFixture(t, perms...)}
	no := false
	op, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "op")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.SetRole(ctx, "system", f.root.ID, op.ID, store.RoleOperator, &no); err != nil {
		t.Fatal(err)
	}
	if f.op, err = f.srv.store.PrincipalByID(ctx, op.ID); err != nil {
		t.Fatal(err)
	}
	if _, f.opTok, err = f.srv.store.CreateCredential(ctx, "system", op.ID, "op", nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// setOperatorCell turns an operator-column cell on or off, as the owner.
func (f *actAsFixture) setOperatorCell(t *testing.T, perm schema.Permission, granted bool) {
	t.Helper()
	doc, err := f.srv.store.Permissions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: []schema.PermissionChangeV1{
		{Permission: perm, Role: schema.PermissionRoleOperator, Granted: granted},
	}}
	if rec := f.do(t, http.MethodPut, "/v1/permissions", f.rootTok, inviteJSON(t, req)); rec.Code != http.StatusOK {
		t.Fatalf("set operator %s=%t = %d %s", perm, granted, rec.Code, rec.Body)
	}
}

func (f *actAsFixture) exportAudit(t *testing.T, tok string) int {
	t.Helper()
	rec := f.do(t, "POST", "/v1/admin/actions", tok, submitBody(schema.AdminActionExportAudit, nil, "", ""))
	return rec.Code
}

func (f *actAsFixture) mint(t *testing.T, tok string, principalID int64) (int, string) {
	t.Helper()
	rec := f.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", principalID), tok, `{"label":"x"}`)
	if rec.Code != http.StatusCreated {
		return rec.Code, ""
	}
	return rec.Code, decodeBody[schema.CreateCredentialResponseV1](t, rec).Token
}

// TestActAsMintDoesNotEscalate is the reproduction of #2286: an operator
// without read_audit_log mints a credential for an AI administrator that
// holds it and reads the audit log through the admin door. It must be refused
// at the mint, and, for a credential that exists anyway, at the door.
func TestActAsMintDoesNotEscalate(t *testing.T) {
	f := newActAsFixture(t, schema.PermReadAuditLog)
	if got := f.exportAudit(t, f.agentTok); got != http.StatusOK {
		t.Fatalf("the agent's own credential: export_audit = %d, want 200", got)
	}
	code, tok := f.mint(t, f.opTok, f.agent.ID)
	if code != http.StatusForbidden {
		t.Fatalf("operator without read_audit_log minted for the agent = %d, want 403", code)
	}
	if tok != "" && f.exportAudit(t, tok) == http.StatusOK {
		t.Fatal("escalation: act_as_members reached export_audit through the agent's grant")
	}
}

// TestActAsSubsetRule is the table for part (a): mint, rotate and hook.
func TestActAsSubsetRule(t *testing.T) {
	ctx := context.Background()
	f := newActAsFixture(t, schema.PermReadAuditLog)
	general, err := f.srv.store.ChannelByName(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	// An owner-made credential of the agent, which an operator may not rotate
	// into their own hands.
	agentCred, _, err := f.srv.store.CreateCredential(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.agent.ID, "owner made", nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalAgent, "plain")
	if err != nil {
		t.Fatal(err)
	}
	setAgentManifest(t, f.srv, plain.ID, nil, general.ID)
	plainCred, _, err := f.srv.store.CreateCredential(ctx, "system", plain.ID, "p", nil)
	if err != nil {
		t.Fatal(err)
	}
	hookBody := func(id int64) string { return fmt.Sprintf(`{"channel":"general","principal":%d}`, id) }

	for _, tt := range []struct {
		name   string
		do     func() int
		want   int
		before func()
	}{
		{name: "operator mints for a granted agent", want: http.StatusForbidden,
			do: func() int { c, _ := f.mint(t, f.opTok, f.agent.ID); return c }},
		{name: "operator rotates a granted agent's credential", want: http.StatusForbidden,
			do: func() int {
				return f.do(t, "POST", fmt.Sprintf("/v1/credentials/%d/rotate", agentCred.ID), f.opTok, "").Code
			}},
		{name: "operator hooks a granted agent", want: http.StatusForbidden,
			do: func() int { return f.do(t, "POST", "/v1/hooks", f.opTok, hookBody(f.agent.ID)).Code }},
		{name: "operator mints for an agent with no grant", want: http.StatusCreated,
			do: func() int { c, _ := f.mint(t, f.opTok, plain.ID); return c }},
		{name: "operator rotates an agent with no grant", want: http.StatusCreated,
			do: func() int {
				return f.do(t, "POST", fmt.Sprintf("/v1/credentials/%d/rotate", plainCred.ID), f.opTok, "").Code
			}},
		{name: "operator mints for a member (regression)", want: http.StatusCreated,
			do: func() int { c, _ := f.mint(t, f.opTok, f.alice.ID); return c }},
		{name: "owner mints for a granted agent", want: http.StatusCreated,
			do: func() int { c, _ := f.mint(t, f.rootTok, f.agent.ID); return c }},
		{name: "owner hooks a granted agent", want: http.StatusCreated,
			do: func() int { return f.do(t, "POST", "/v1/hooks", f.rootTok, hookBody(f.agent.ID)).Code }},
		{name: "operator who holds the grant mints for the agent", want: http.StatusCreated,
			before: func() { f.setOperatorCell(t, schema.PermReadAuditLog, true) },
			do:     func() int { c, _ := f.mint(t, f.opTok, f.agent.ID); return c }},
		{name: "operator who holds the grant rotates", want: http.StatusCreated,
			do: func() int {
				return f.do(t, "POST", fmt.Sprintf("/v1/credentials/%d/rotate", agentCred.ID), f.opTok, "").Code
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.before != nil {
				tt.before()
			}
			if got := tt.do(); got != tt.want {
				t.Fatalf("status = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestAdminDoorChecksTheCredentialsIssuer is part (b): a credential that
// exists (made before the fix, or by an issuer who has since lost a grant)
// runs on the agent's grant only if its provisioning made it, an owner or the
// host issued it, or its issuer still holds the grant now.
func TestAdminDoorChecksTheCredentialsIssuer(t *testing.T) {
	f := newActAsFixture(t, schema.PermReadAuditLog)
	// issuedBy rewrites a credential's issuer, as a database written before
	// the subset rule would have it.
	issue := func(issuer int64) string {
		t.Helper()
		_, tok, err := f.srv.store.CreateCredential(context.Background(), "system", f.agent.ID, "legacy", nil)
		if err != nil {
			t.Fatal(err)
		}
		var res error
		if issuer == 0 {
			_, res = f.db.Exec("UPDATE credentials SET issued_by = NULL WHERE id = (SELECT MAX(id) FROM credentials)")
		} else {
			_, res = f.db.Exec("UPDATE credentials SET issued_by = ? WHERE id = (SELECT MAX(id) FROM credentials)", issuer)
		}
		if res != nil {
			t.Fatal(res)
		}
		return tok
	}
	for _, tt := range []struct {
		name   string
		issuer int64
		want   int
	}{
		{"made by the host", 0, http.StatusOK},
		{"made by an owner", f.root.ID, http.StatusOK},
		{"made by the agent itself", f.agent.ID, http.StatusOK},
		{"made by an operator without the grant", f.op.ID, http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := f.exportAudit(t, issue(tt.issuer)); got != tt.want {
				t.Fatalf("export_audit = %d, want %d", got, tt.want)
			}
		})
	}

	t.Run("an issuer who loses the grant after minting", func(t *testing.T) {
		f.setOperatorCell(t, schema.PermReadAuditLog, true)
		tok := issue(f.op.ID)
		if got := f.exportAudit(t, tok); got != http.StatusOK {
			t.Fatalf("while the issuer holds read_audit_log: export_audit = %d, want 200", got)
		}
		f.setOperatorCell(t, schema.PermReadAuditLog, false)
		if got := f.exportAudit(t, tok); got != http.StatusForbidden {
			t.Fatalf("after the issuer lost it: export_audit = %d, want 403", got)
		}
	})
}

// TestWideningRevokesNonOwnerIssuedAccess is part (c): widening an agent's
// Permissions revokes its credentials and hooks that neither it, an owner nor
// the host issued, and audits each without a secret.
func TestWideningRevokesNonOwnerIssuedAccess(t *testing.T) {
	ctx := context.Background()
	f := newActAsFixture(t) // an agent with no grant yet
	general, err := f.srv.store.ChannelByName(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	opActor := fmt.Sprintf("principal:%d", f.op.ID)
	_, opTok, err := f.srv.store.CreateCredential(ctx, opActor, f.agent.ID, "by operator", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, ownerTok, err := f.srv.store.CreateCredential(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.agent.ID, "by owner", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.srv.store.CreateHook(ctx, opActor, "operator-hook-token", general.ID, f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.srv.store.CreateHook(ctx, fmt.Sprintf("principal:%d", f.root.ID), "owner-hook-token", general.ID, f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	live := func(tok string) bool {
		_, err := f.srv.store.ResolveCredential(ctx, tok)
		return err == nil
	}
	if !live(opTok) || !live(ownerTok) {
		t.Fatal("setup: credentials should be live")
	}

	// Narrowing or an unchanged grant revokes nothing; widening does.
	f.grant(t, f.agent.ID, schema.PermReadAuditLog)
	if live(opTok) {
		t.Error("the operator-issued credential survived the grant widening")
	}
	if !live(ownerTok) || !live(f.agentTok) {
		t.Error("an owner-issued or host-issued credential was revoked")
	}
	_, opHookErr := f.srv.store.HookByToken(ctx, "operator-hook-token")
	_, ownerHookErr := f.srv.store.HookByToken(ctx, "owner-hook-token")
	if opHookErr == nil || ownerHookErr != nil {
		t.Errorf("hooks after widening: operator's err=%v, owner's err=%v; want a refusal, nil", opHookErr, ownerHookErr)
	}
	var revoked []string
	for _, e := range f.audit(t) {
		if e.Action == "credential_revoked" || e.Action == "hook_revoked" {
			revoked = append(revoked, e.Action+" "+e.Detail)
		}
		for _, secret := range []string{opTok, ownerTok, "operator-hook-token", "owner-hook-token"} {
			if strings.Contains(e.Detail, secret) {
				t.Fatalf("audit row %s names a secret", e.Action)
			}
		}
	}
	if len(revoked) != 2 {
		t.Errorf("revocation audit rows = %v, want one credential and one hook", revoked)
	}

	// An unchanged or narrower grant revokes nothing more.
	_, tok2, err := f.srv.store.CreateCredential(ctx, "system", f.agent.ID, "again", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.grant(t, f.agent.ID, schema.PermReadAuditLog)
	f.grant(t, f.agent.ID)
	if !live(tok2) {
		t.Error("a credential was revoked without a widening")
	}
}
