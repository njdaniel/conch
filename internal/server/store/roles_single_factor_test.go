package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSetRolePromotionRevokesSingleFactorSignIns (issue #3025): promoting a
// member to operator, or to owner, revokes in the same transaction every
// renewable, non-kept credential of theirs, each audited with reason
// promoted_single_factor_sign_in, under every CONCHD_OPERATOR_TOTP setting
// (ADR-012: no operator sign-in renews, password-only allowed or not). Their
// fixed-expiry and never-expiring credentials stand, the promoting owner's
// credentials and a bystander's are untouched, and a demotion revokes no
// renewable credential and restores nothing.
func TestSetRolePromotionRevokesSingleFactorSignIns(t *testing.T) {
	ctx := context.Background()
	settings := []struct {
		name         string
		mode         Mode
		passwordOnly bool
	}{
		{"required", ModeNormal, false},
		{"optional", ModeNormal, true},
		{"temporary", ModeTemporary, true},
	}
	changes := []struct {
		name string
		// demote promotes the target first, issues the credentials, then
		// demotes: the change under test is the demotion.
		demote bool
		role   Role
		owner  *bool
		// wantSingleFactor is whether the target's renewable credentials
		// are revoked with the promotion reason; wantAll whether every
		// credential of theirs is revoked (the owner mark).
		wantSingleFactor bool
		wantAll          bool
	}{
		{name: "member to operator", role: RoleOperator, wantSingleFactor: true},
		{name: "member to owner", role: RoleOperator, owner: boolPtr(true), wantSingleFactor: true, wantAll: true},
		{name: "operator to member", demote: true, role: RoleMember},
	}
	for _, st := range settings {
		for _, tt := range changes {
			t.Run(st.name+"/"+tt.name, func(t *testing.T) {
				s := openTestStore(t)
				if _, err := s.StartMode(ctx, st.mode, st.passwordOnly, credentialNow()); err != nil {
					t.Fatal(err)
				}
				owner, _, _, err := s.BootstrapOperator(ctx, "owner1")
				if err != nil {
					t.Fatal(err)
				}
				actor := principalActor(owner.ID)
				// The promoting owner's own renewable credential.
				ownerRenewable, _, err := s.CreateRenewableCredential(ctx, actor, owner.ID, "owner renewable", 30*24*time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				target, err := s.CreatePrincipal(ctx, PrincipalHuman, "dave")
				if err != nil {
					t.Fatal(err)
				}
				bystander, err := s.CreatePrincipal(ctx, PrincipalHuman, "erin")
				if err != nil {
					t.Fatal(err)
				}
				if tt.demote {
					if _, err := s.SetRole(ctx, actor, owner.ID, target.ID, RoleOperator, nil); err != nil {
						t.Fatal(err)
					}
				}

				// The target's credentials: two renewable (a sign-in link's
				// or an invite's kind, and an operator's renewable issue),
				// one with a fixed expiry and one that never expires.
				var renewable, fixed []int64
				for i := range 2 {
					c, _, err := s.CreateRenewableCredential(ctx, actor, target.ID, fmt.Sprintf("renewable %d", i), 30*24*time.Hour)
					if err != nil {
						t.Fatal(err)
					}
					renewable = append(renewable, c.ID)
				}
				// A member's own sign-in is self-made (issue #2042).
				if _, err := s.db.Exec("UPDATE credentials SET self_made = 1 WHERE id = ?", renewable[0]); err != nil {
					t.Fatal(err)
				}
				exp := credentialNow().Add(24 * time.Hour)
				for _, e := range []*time.Time{&exp, nil} {
					c, _, err := s.CreateCredential(ctx, actor, target.ID, "fixed", e)
					if err != nil {
						t.Fatal(err)
					}
					fixed = append(fixed, c.ID)
				}
				bystanderCred, _, err := s.CreateRenewableCredential(ctx, actor, bystander.ID, "bystander", 30*24*time.Hour)
				if err != nil {
					t.Fatal(err)
				}

				res, err := s.SetRole(ctx, actor, owner.ID, target.ID, tt.role, tt.owner)
				if err != nil {
					t.Fatal(err)
				}
				if !res.Changed {
					t.Fatal("the role change changed nothing")
				}
				var wantIDs []int64
				if tt.wantSingleFactor {
					wantIDs = renewable
				}
				if !slices.Equal(res.SingleFactorCredentialsRevoked, wantIDs) {
					t.Errorf("single-factor credentials revoked = %v, want %v", res.SingleFactorCredentialsRevoked, wantIDs)
				}
				wantCount := len(wantIDs)
				if tt.wantAll {
					wantCount = len(renewable) + len(fixed)
				}
				if res.CredentialsRevoked != wantCount {
					t.Errorf("credentials revoked = %d, want %d", res.CredentialsRevoked, wantCount)
				}

				revoked := func(id int64) bool {
					t.Helper()
					var r bool
					if err := s.db.QueryRow("SELECT revoked_at IS NOT NULL FROM credentials WHERE id = ?", id).Scan(&r); err != nil {
						t.Fatal(err)
					}
					return r
				}
				for _, id := range renewable {
					if got := revoked(id); got != (tt.wantSingleFactor || tt.wantAll) {
						t.Errorf("renewable credential %d revoked = %v", id, got)
					}
				}
				for _, id := range fixed {
					if got := revoked(id); got != tt.wantAll {
						t.Errorf("fixed credential %d revoked = %v, want %v", id, got, tt.wantAll)
					}
				}
				if revoked(ownerRenewable.ID) {
					t.Error("the promoting owner's credential was revoked")
				}
				if revoked(bystanderCred.ID) {
					t.Error("the bystander's credential was revoked")
				}

				// The audit: one credential_revoked row per renewable
				// credential, with the distinct reason, and none other.
				events, err := s.ListAuditEvents(ctx, 0, 1000)
				if err != nil {
					t.Fatal(err)
				}
				var reasoned []string
				for _, e := range events {
					if e.Action == "credential_revoked" && strings.HasSuffix(e.Detail, " reason="+promotedSingleFactorReason) {
						if e.Actor != actor || e.Subject != principalActor(target.ID) {
							t.Errorf("credential_revoked by %q on %q, want %q on %q", e.Actor, e.Subject, actor, principalActor(target.ID))
						}
						reasoned = append(reasoned, e.Detail)
					}
				}
				if len(reasoned) != len(wantIDs) {
					t.Errorf("credential_revoked rows with reason %s = %q, want %d", promotedSingleFactorReason, reasoned, len(wantIDs))
				}
				for _, id := range wantIDs {
					if !slices.ContainsFunc(reasoned, func(d string) bool { return strings.HasPrefix(d, fmt.Sprintf("credential=%d ", id)) }) {
						t.Errorf("no promotion row for credential %d in %q", id, reasoned)
					}
				}
				// The role change's own row counts them.
				var changed int
				for _, e := range events {
					if e.Action == AuditPrincipalRoleChanged && strings.Contains(e.Detail, fmt.Sprintf("credentials_revoked=%d ", wantCount)) &&
						strings.Contains(e.Detail, "to="+string(tt.role)) {
						changed++
					}
				}
				if changed != 1 {
					t.Errorf("principal_role_changed rows counting %d revocations = %d, want 1", wantCount, changed)
				}
			})
		}
	}
}
