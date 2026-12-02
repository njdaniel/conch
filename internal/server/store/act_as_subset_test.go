package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #2286: the subset rule at the store (design 03 section 3.6).

// The sweep shipped in v0.1.0-alpha.24 as migration 60; a released migration
// never changes number, so later migrations go after it.
func TestAgentAccessSweepIsMigration60(t *testing.T) {
	if agentAccessSweepMigration != 60 || len(migrations) < agentAccessSweepMigration {
		t.Errorf("agentAccessSweepMigration = %d with %d migrations, want 60 (released in alpha.24)", agentAccessSweepMigration, len(migrations))
	}
	if migrationSteps[agentAccessSweepMigration] == nil {
		t.Error("the sweep is not registered as a migration step")
	}
}

// TestIssuerMustCoverTheAgentGrant is part (a) at the store: the table covers
// issue, rotation and hooks, with the actor re-read in the transaction.
func TestIssuerMustCoverTheAgentGrant(t *testing.T) {
	ctx := context.Background()
	f := newAIAdminFixture(t)
	f.put(t, f.ownerA, schema.PermReadAuditLog, schema.PermManageChannels)
	general := f.admin
	plain, err := f.s.CreatePrincipal(ctx, PrincipalAgent, "plain")
	if err != nil {
		t.Fatal(err)
	}
	cred, _, err := f.s.CreateCredential(ctx, f.ownerA, f.agent.ID, "owner made", nil)
	if err != nil {
		t.Fatal(err)
	}
	op, owner := principalActor(f.op.ID), f.ownerA

	for _, tt := range []struct {
		name    string
		do      func() error
		wantErr bool
	}{
		{"operator issues to the granted agent", func() error {
			_, _, err := f.s.CreateCredential(ctx, op, f.agent.ID, "x", nil)
			return err
		}, true},
		{"operator issues a renewable one", func() error {
			_, _, err := f.s.CreateRenewableCredential(ctx, op, f.agent.ID, "x", 3600e9)
			return err
		}, true},
		{"operator rotates the owner's credential", func() error {
			_, _, err := f.s.RotateCredential(ctx, op, cred.ID)
			return err
		}, true},
		{"operator hooks the granted agent", func() error {
			_, err := f.s.CreateHook(ctx, op, "tok-op", general.ID, f.agent.ID)
			return err
		}, true},
		{"operator issues to an agent with no grant", func() error {
			_, _, err := f.s.CreateCredential(ctx, op, plain.ID, "x", nil)
			return err
		}, false},
		{"operator issues to a member", func() error {
			_, _, err := f.s.CreateCredential(ctx, op, f.alice.ID, "x", nil)
			return err
		}, false},
		{"owner issues to the granted agent", func() error {
			_, _, err := f.s.CreateCredential(ctx, owner, f.agent.ID, "x", nil)
			return err
		}, false},
		{"the host issues to the granted agent", func() error {
			_, _, err := f.s.CreateCredential(ctx, "system", f.agent.ID, "x", nil)
			return err
		}, false},
		// An agent never holds act_as_members (it is not agent-grantable), so
		// the in-transaction check of #2306 (G04) refuses it before the subset
		// rule is reached; the subset rule's exemption for a principal issuing
		// to itself is exercised on its own below.
		{"the agent issues to itself", func() error {
			_, _, err := f.s.CreateCredential(ctx, principalActor(f.agent.ID), f.agent.ID, "x", nil)
			return err
		}, true},
		{"owner hooks the granted agent", func() error {
			_, err := f.s.CreateHook(ctx, owner, "tok-owner", general.ID, f.agent.ID)
			return err
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.do()
			var denied *PermissionError
			isDenied := errors.As(err, &denied) && errors.Is(err, ErrPermissionDenied)
			switch {
			case tt.wantErr && !isDenied:
				t.Fatalf("err = %v, want a permission_denied refusal", err)
			case tt.wantErr && denied.Permission != schema.PermReadAuditLog && denied.Permission != schema.PermManageChannels && denied.Permission != schema.PermActAsMembers:
				t.Errorf("refusal names %q, want a permission of the grant", denied.Permission)
			case !tt.wantErr && err != nil:
				t.Fatalf("err = %v, want none", err)
			}
		})
	}
}

// TestSubsetRuleExemptsAPrincipalIssuingToItself keeps part (a)'s self
// exemption covered where it still lives: in the rule itself, which an agent
// cannot reach through CreateCredential now that issuing asks act_as_members
// in the transaction and no agent can hold it (G04, #2306). An agent without
// act_as_members is refused with that permission.
func TestSubsetRuleExemptsAPrincipalIssuingToItself(t *testing.T) {
	ctx := context.Background()
	f := newAIAdminFixture(t)
	f.put(t, f.ownerA, schema.PermReadAuditLog, schema.PermManageChannels)
	self := principalActor(f.agent.ID)
	if err := f.s.withImmediateTx(ctx, func(tx execer) error {
		return issuerCoversTargetTx(ctx, tx, self, f.agent.ID)
	}); err != nil {
		t.Fatalf("self issue under the subset rule = %v, want none", err)
	}
	_, _, err := f.s.CreateCredential(ctx, self, f.agent.ID, "x", nil)
	var denied *PermissionError
	if !errors.As(err, &denied) || denied.Permission != schema.PermActAsMembers {
		t.Fatalf("an agent without act_as_members: err = %v, want a refusal naming act_as_members", err)
	}
}

// TestCredentialMayUseAgentGrant is part (b) at the store.
func TestCredentialMayUseAgentGrant(t *testing.T) {
	ctx := context.Background()
	f := newAIAdminFixture(t)
	f.put(t, f.ownerA, schema.PermManageChannels)
	// The default operator column holds manage_channels, so the operator
	// covers this grant until the owner turns the cell off.
	mk := func(actor string, agent int64) int64 {
		t.Helper()
		c, _, err := f.s.CreateCredential(ctx, actor, agent, "c", nil)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	other, err := f.s.CreatePrincipal(ctx, PrincipalAgent, "other")
	if err != nil {
		t.Fatal(err)
	}
	byOp := mk(principalActor(f.op.ID), f.agent.ID)
	byOwner := mk(f.ownerA, f.agent.ID)
	byHost := mk("system", f.agent.ID)
	// A credential the agent's own provisioning made: an agent cannot issue
	// one through CreateCredential (act_as_members, G04), so the host makes
	// it and the row is marked as the agent's own.
	bySelf := mk("system", f.agent.ID)
	if _, err := f.s.db.Exec("UPDATE credentials SET issued_by = ? WHERE id = ?", f.agent.ID, bySelf); err != nil {
		t.Fatal(err)
	}
	otherCred := mk("system", other.ID)
	for _, tt := range []struct {
		name string
		id   int64
		want bool
	}{
		{"operator who holds the grant", byOp, true},
		{"owner", byOwner, true},
		{"host", byHost, true},
		{"the agent itself", bySelf, true},
		{"another principal's credential", otherCred, false},
		{"an unknown credential", 99999, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := f.s.CredentialMayUseAgentGrant(ctx, tt.id, f.agent.ID)
			if err != nil || got != tt.want {
				t.Fatalf("= %v, %v; want %v", got, err, tt.want)
			}
		})
	}
	t.Run("the issuer loses the permission", func(t *testing.T) {
		if _, err := f.s.db.Exec(`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES ('operator', ?, 0, 0)
			ON CONFLICT (role, permission) DO UPDATE SET granted = 0`, string(schema.PermManageChannels)); err != nil {
			t.Fatal(err)
		}
		if got, err := f.s.CredentialMayUseAgentGrant(ctx, byOp, f.agent.ID); err != nil || got {
			t.Fatalf("after the loss = %v, %v; want false", got, err)
		}
		if got, err := f.s.CredentialMayUseAgentGrant(ctx, byOwner, f.agent.ID); err != nil || !got {
			t.Fatalf("an owner's credential after the loss = %v, %v; want true", got, err)
		}
	})
}

// TestSweepForeignIssuedAgentAccess is part (d): the migration step revokes
// what an operator issued to an agent with admin Permissions, audits each
// without a secret, leaves everything else, and is a no-op the second time.
func TestSweepForeignIssuedAgentAccess(t *testing.T) {
	ctx := context.Background()
	f := newAIAdminFixture(t)
	general := f.admin
	plain, err := f.s.CreatePrincipal(ctx, PrincipalAgent, "plain")
	if err != nil {
		t.Fatal(err)
	}
	// As the database stood before the rule: operator-issued rows exist for
	// an agent that is granted later, and for one that never is.
	seedCred := func(agent int64, issuer string) (int64, string) {
		t.Helper()
		c, tok, err := f.s.CreateCredential(ctx, issuer, agent, "legacy", nil)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID, tok
	}
	opCred, opTok := seedCred(f.agent.ID, principalActor(f.op.ID))
	ownerCred, _ := seedCred(f.agent.ID, f.ownerA)
	hostCred, _ := seedCred(f.agent.ID, "system")
	plainOpCred, _ := seedCred(plain.ID, principalActor(f.op.ID))
	if _, err := f.s.CreateHook(ctx, principalActor(f.op.ID), "legacy-op-hook", general.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CreateHook(ctx, f.ownerA, "legacy-owner-hook", general.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	// The grant is written straight into the table: PutAgentManifest would
	// itself revoke on widening.
	f.put(t, f.ownerA)
	if _, err := f.s.db.Exec(`UPDATE agent_manifests SET permissions = '["read_audit_log"]' WHERE principal_id = ?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}

	sweep := func() {
		t.Helper()
		tx, err := f.s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := sweepForeignIssuedAgentAccess(ctx, tx); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	revoked := func(id int64) bool {
		var n int
		if err := f.s.db.QueryRow("SELECT COUNT(*) FROM credentials WHERE id = ? AND revoked_at IS NOT NULL", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	sweep()
	for _, tt := range []struct {
		name string
		id   int64
		want bool
	}{
		{"operator-issued, agent granted", opCred, true},
		{"owner-issued", ownerCred, false},
		{"host-issued", hostCred, false},
		{"operator-issued, agent never granted", plainOpCred, false},
	} {
		if got := revoked(tt.id); got != tt.want {
			t.Errorf("%s: revoked = %v, want %v", tt.name, got, tt.want)
		}
	}
	if _, err := f.s.HookByToken(ctx, "legacy-op-hook"); err == nil {
		t.Error("the operator's hook survived the sweep")
	}
	if _, err := f.s.HookByToken(ctx, "legacy-owner-hook"); err != nil {
		t.Errorf("the owner's hook did not survive: %v", err)
	}
	if n, h, s := countAudit(t, f.s, "credential_revoked"), countAudit(t, f.s, "hook_revoked"), countAudit(t, f.s, AuditAgentAccessRevoked); n != 1 || h != 1 || s != 1 {
		t.Errorf("audit rows credential_revoked=%d hook_revoked=%d %s=%d; want 1, 1, 1", n, h, AuditAgentAccessRevoked, s)
	}
	events, err := f.s.ListAuditEvents(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		for _, secret := range []string{opTok, "legacy-op-hook", "legacy-owner-hook"} {
			if strings.Contains(e.Detail, secret) {
				t.Fatalf("audit row %s names a secret", e.Action)
			}
		}
	}
	sweep()
	if n := countAudit(t, f.s, AuditAgentAccessRevoked); n != 1 {
		t.Errorf("a second sweep wrote %d summary rows, want it to change nothing (1 in all)", n)
	}
}

// TestSweepRunsOnUpgradeFromThePriorSchema: a database at the schema before the sweep holding an
// operator-issued credential and hook of an agent with admin Permissions is
// swept by migration 60 when this build opens it; an owner's and the host's
// are left, and the sweep is audited without a secret.
func TestSweepRunsOnUpgradeFromThePriorSchema(t *testing.T) {
	seed := []string{
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(1, 'human', 'owner', 'owner', 'owner', 'operator', 1, 1, 0, 1),
			(2, 'human', 'op', 'op', 'op', 'operator', 0, 1, 1, 2),
			(3, 'agent', 'bot', 'bot', 'bot', 'member', 0, 0, 0, 3)`,
		`INSERT INTO channels (id, name, name_key, name_skel, created_at) VALUES (1, 'general', 'general', 'general', 1)`,
		`INSERT INTO agent_manifests (principal_id, display_name, tier, capabilities, channels, rate_limits, permissions, admin, created_at, updated_at)
			VALUES (3, 'bot', 'A', '[]', '[]', '[]', '["read_audit_log"]', '', 1, 1)`,
		`INSERT INTO credentials (id, principal_id, label, token_hash, created_at, issued_by) VALUES
			(10, 3, 'by operator', 'h10', 1, 2), (11, 3, 'by owner', 'h11', 1, 1), (12, 3, 'by host', 'h12', 1, NULL)`,
		`INSERT INTO hooks (id, token_hash, label, channel_id, principal_id, created_at, issued_by) VALUES
			(20, 'hh20', '', 1, 3, 1, 2), (21, 'hh21', '', 1, 3, 1, 1)`,
	}
	s, _ := migrateTo(t, agentAccessSweepMigration-1, seed)
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d, %v; want %d", version, err, len(migrations))
	}
	for _, c := range []struct {
		table string
		id    int64
		want  bool
	}{{"credentials", 10, true}, {"credentials", 11, false}, {"credentials", 12, false}, {"hooks", 20, true}, {"hooks", 21, false}} {
		var n int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM "+c.table+" WHERE id = ? AND revoked_at IS NOT NULL", c.id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n == 1) != c.want {
			t.Errorf("%s %d revoked = %v, want %v", c.table, c.id, n == 1, c.want)
		}
	}
	if n := countAudit(t, s, AuditAgentAccessRevoked); n != 1 {
		t.Errorf("%s rows = %d, want 1", AuditAgentAccessRevoked, n)
	}
	if n, h := countAudit(t, s, "credential_revoked"), countAudit(t, s, "hook_revoked"); n != 1 || h != 1 {
		t.Errorf("credential_revoked=%d hook_revoked=%d, want 1 and 1", n, h)
	}
}
