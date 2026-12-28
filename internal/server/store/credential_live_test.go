package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestDecisionNeedsALiveCredential: the deciding transaction refuses a
// credential that ended after the request was authenticated (issue #3426),
// whatever the approval gates, and writes nothing.
func TestDecisionNeedsALiveCredential(t *testing.T) {
	ctx := context.Background()
	past := time.Now().Add(-time.Minute).UnixMilli()
	for _, tt := range []struct {
		name, update string
		args         []any
		kept, live   bool
		passwordOnly bool // the server lets operators do without one
	}{
		{name: "live", live: true},
		{name: "revoked", update: "UPDATE credentials SET revoked_at = ? WHERE id = ?", args: []any{past}},
		{name: "revoked kept sign-in", update: "UPDATE credentials SET revoked_at = ?, kept = 1, device_name = 'Phone', idle_ms = 604800000 WHERE id = ?", args: []any{past}, kept: true},
		{name: "revoked kept sign-in where the authenticator is optional", update: "UPDATE credentials SET revoked_at = ?, kept = 1, device_name = 'Phone', idle_ms = 604800000 WHERE id = ?", args: []any{past}, passwordOnly: true},
		{name: "expired", update: "UPDATE credentials SET expires_at = ? WHERE id = ?", args: []any{past}},
		{name: "of an older generation", update: "UPDATE credentials SET auth_generation = auth_generation - 1 WHERE id = ?"},
	} {
		for _, gated := range []bool{false, true} {
			name := tt.name + ", ordinary approval"
			if gated {
				name = tt.name + ", admin approval"
			}
			t.Run(name, func(t *testing.T) {
				f := newAIAdminFixture(t)
				f.seatDecider(t, f.op.ID)
				cred, _, err := f.s.CreateCredential(ctx, "system", f.op.ID, "decides", nil)
				if err != nil {
					t.Fatal(err)
				}
				a, option := f.ordinaryApproval(t, f.agent.ID), "yes"
				if gated {
					a, option = f.gatedApproval(t, f.agent.ID, 1), "run"
				}
				if tt.passwordOnly {
					if _, err := f.s.db.ExecContext(ctx, "INSERT INTO server_mode (id, mode, password_only, updated_at) VALUES (1, 'normal', 1, 1) ON CONFLICT (id) DO UPDATE SET password_only = 1"); err != nil {
						t.Fatal(err)
					}
				}
				if tt.update != "" {
					if _, err := f.s.db.ExecContext(ctx, tt.update, append(tt.args[:len(tt.args):len(tt.args)], cred.ID)...); err != nil {
						t.Fatal(err)
					}
				}
				_, res, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, cred.ID, time.Now), a.ID, f.op.ID, option, "x")
				if tt.live {
					if err != nil || res == nil {
						t.Fatalf("decision = %v, %v; want resolved", res, err)
					}
					return
				}
				want := ErrCredentialInvalid
				if tt.kept {
					want = ErrReauthRequired // a dead kept sign-in has no standing proof either
				}
				if !errors.Is(err, want) || res != nil {
					t.Fatalf("decision = %v, %v; want %v", res, err, want)
				}
				after, err := f.s.ApprovalByID(ctx, a.ID)
				if err != nil || after.State != schema.ApprovalStatePending {
					t.Errorf("state = %s, %v; want pending", after.State, err)
				}
				var n int
				if err := f.s.db.QueryRow("SELECT COUNT(*) FROM approval_decisions WHERE approval_id = ?", a.ID).Scan(&n); err != nil || n != 0 {
					t.Errorf("decisions = %d, %v; want none", n, err)
				}
			})
		}
	}
}

// TestRequestCredentialLive: the middleware's second look admits a setup
// credential only as the setup credential it resolved, and refuses every
// credential CredentialLive refuses.
func TestRequestCredentialLive(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name          string
		resolvedScope schema.CredentialScope
		update        string
		want          bool
	}{
		{"full", schema.CredentialScopeFull, "", true},
		{"full, revoked", schema.CredentialScopeFull, "UPDATE credentials SET revoked_at = 1 WHERE id = ?", false},
		{"full, expired", schema.CredentialScopeFull, "UPDATE credentials SET expires_at = 1 WHERE id = ?", false},
		{"full, narrowed to setup since", schema.CredentialScopeFull, "UPDATE credentials SET scope = 'setup' WHERE id = ?", false},
		{"setup", schema.CredentialScopeSetup, "UPDATE credentials SET scope = 'setup' WHERE id = ?", true},
		{"setup, finished since", schema.CredentialScopeSetup, "UPDATE credentials SET scope = 'full' WHERE id = ?", true},
		{"setup, revoked", schema.CredentialScopeSetup, "UPDATE credentials SET scope = 'setup', revoked_at = 1 WHERE id = ?", false},
		{"setup, expired", schema.CredentialScopeSetup, "UPDATE credentials SET scope = 'setup', expires_at = 1 WHERE id = ?", false},
		{"setup, older generation", schema.CredentialScopeSetup, "UPDATE credentials SET scope = 'setup', auth_generation = auth_generation - 1 WHERE id = ?", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAIAdminFixture(t)
			cred, _, err := f.s.CreateCredential(ctx, "system", f.op.ID, "x", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tt.update != "" {
				if _, err := f.s.db.ExecContext(ctx, tt.update, cred.ID); err != nil {
					t.Fatal(err)
				}
			}
			live, err := f.s.RequestCredentialLive(ctx, RequestCredential{ID: cred.ID, Scope: tt.resolvedScope})
			if err != nil || live != tt.want {
				t.Errorf("live = %v, %v; want %v", live, err, tt.want)
			}
		})
	}
	f := newAIAdminFixture(t)
	if live, err := f.s.RequestCredentialLive(ctx, RequestCredential{ID: 9999, Scope: schema.CredentialScopeFull}); err != nil || live {
		t.Errorf("unknown credential: live = %v, %v; want false", live, err)
	}
}
