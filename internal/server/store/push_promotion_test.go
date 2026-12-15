package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestSetRolePromotionEndsPush (issue #2875): promoting a member revokes, in
// the same transaction, the credentials of theirs that held a push
// registration and ends every registration they have, each audited; their
// other credentials stand; another principal's are untouched (isolation);
// and a demotion restores nothing.
func TestSetRolePromotionEndsPush(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		// registered is how many of the target's three credentials hold a
		// registration (the first n).
		registered int
		// owner sets the owner mark too, which revokes every credential.
		owner bool
		// demote demotes the target first, so the change is a demotion of an
		// operator who registered after their promotion.
		demote bool
		// before is what happens to the first registration before the
		// change: "" nothing, "rejected", "stale" or "self" end it (its
		// credential still held one, and is revoked all the same), "off"
		// turns its credential's notifications off (it stays registered).
		before      string
		wantRevoked int
	}{
		{name: "promote with registrations", registered: 2, wantRevoked: 2},
		{name: "promote with one registration", registered: 1, wantRevoked: 1},
		{name: "promote without registrations", registered: 0, wantRevoked: 0},
		{name: "promote to owner with a registration", registered: 1, owner: true, wantRevoked: 3},
		{name: "demote an operator who registered", registered: 1, demote: true, wantRevoked: 0},
		{name: "a registration rejected by the provider before the promotion", registered: 1, before: "rejected", wantRevoked: 1},
		{name: "a registration ended stale before the promotion", registered: 1, before: "stale", wantRevoked: 1},
		{name: "a registration deleted by its own sign-in before the promotion", registered: 2, before: "self", wantRevoked: 2},
		{name: "a sign-in with notifications off", registered: 1, before: "off", wantRevoked: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			owner, _, _, err := s.BootstrapOperator(ctx, "owner1")
			if err != nil {
				t.Fatal(err)
			}
			actor := principalActor(owner.ID)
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
			var creds []int64
			var regs []schema.PushRegistrationV1
			for i := range 3 {
				c := credentialOf(t, s, target, "c")
				creds = append(creds, c)
				if i < tt.registered {
					regs = append(regs, registerPush(t, s, c, webPushTarget("-dave")))
				}
			}
			otherCred := credentialOf(t, s, bystander, "phone")
			otherReg := registerPush(t, s, otherCred, webPushTarget("-erin"))
			firstReason := schema.PushRegistrationEndCredentialRevoked // how regs[0] ends
			switch tt.before {
			case "rejected":
				if _, err := s.EndPushRegistrationRejected(ctx, regs[0].ID, notificationsT0); err != nil {
					t.Fatal(err)
				}
				firstReason = schema.PushRegistrationEndProviderRejected
			case "stale":
				if err := s.withImmediateTx(ctx, func(tx execer) error {
					_, err := expirePushRegistrationsTx(ctx, tx, "system", "id = ?", []any{regs[0].ID},
						schema.PushRegistrationEndStale, notificationsT0)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				firstReason = schema.PushRegistrationEndStale
			case "self":
				if err := s.DeletePushRegistration(ctx, creds[0], regs[0].ID, notificationsT0); err != nil {
					t.Fatal(err)
				}
				firstReason = schema.PushRegistrationEndSelf
			case "off":
				putPrefs(t, s, creds[0], schema.NotificationPreferencesV1{Policy: schema.NotificationPolicyOff, Muted: []int64{}})
			}
			endedBefore := firstReason != schema.PushRegistrationEndCredentialRevoked

			role, ownerMark := RoleOperator, (*bool)(nil)
			if tt.owner {
				ownerMark = boolPtr(true)
			}
			if tt.demote {
				role = RoleMember
			}
			res, err := s.SetRole(ctx, actor, owner.ID, target.ID, role, ownerMark)
			if err != nil {
				t.Fatal(err)
			}
			if res.CredentialsRevoked != tt.wantRevoked {
				t.Errorf("credentials revoked = %d, want %d", res.CredentialsRevoked, tt.wantRevoked)
			}
			if !tt.demote {
				if want := creds[:tt.registered]; !slices.Equal(res.PushCredentialsRevoked, want) {
					t.Errorf("push credentials revoked = %v, want %v", res.PushCredentialsRevoked, want)
				}
			}

			for i, c := range creds {
				wantRevoked := !tt.demote && (i < tt.registered || tt.owner)
				var revoked bool
				if err := s.db.QueryRow("SELECT revoked_at IS NOT NULL FROM credentials WHERE id = ?", c).Scan(&revoked); err != nil {
					t.Fatal(err)
				}
				if revoked != wantRevoked {
					t.Errorf("credential %d revoked = %v, want %v", i, revoked, wantRevoked)
				}
			}
			reasonOf := func(i int) schema.PushRegistrationEndReason {
				if i == 0 {
					return firstReason
				}
				return schema.PushRegistrationEndCredentialRevoked
			}
			for i, r := range regs {
				if tt.demote {
					// A demotion ends nothing (it restores nothing either).
					if row := pushRowOf(t, s, r.ID); row.state != "active" {
						t.Errorf("a demotion ended registration %s: %+v", r.ID, row)
					}
					continue
				}
				requireEnded(t, s, r.ID, reasonOf(i))
			}
			if row := pushRowOf(t, s, otherReg.ID); row.state != "active" {
				t.Errorf("the bystander's registration = %+v, want active", row)
			}
			if live, err := s.PushRegistrationLive(ctx, otherReg.ID, notificationsT0); err != nil || !live {
				t.Errorf("the bystander's registration live = %v, %v", live, err)
			}

			// The audit: one credential_revoked row per credential the push
			// step took, and one push_registration_ended row per registration.
			if !tt.demote && !tt.owner {
				n := 0
				for _, d := range pushAuditDetails(t, s, "credential_revoked") {
					if strings.Contains(d, "reason=promoted to operator") {
						n++
					}
				}
				if n != tt.registered {
					t.Errorf("%d credential_revoked rows for the promotion, want %d", n, tt.registered)
				}
			}
			ended := 0
			for _, d := range pushAuditDetails(t, s, schema.AuditActionPushRegistrationEnded) {
				for _, r := range regs {
					if d == pushDetail(r.ID, "webpush", string(schema.PushRegistrationEndCredentialRevoked)) {
						ended++
					}
				}
			}
			want := len(regs)
			if endedBefore {
				want--
			}
			if tt.demote && ended != 0 || !tt.demote && ended != want {
				t.Errorf("%d push_registration_ended rows, want %d", ended, want)
			}
			if tt.demote {
				return
			}

			// Demotion restores nothing: the credentials stay revoked and the
			// registrations ended.
			if _, err := s.SetRole(ctx, actor, owner.ID, target.ID, RoleMember, boolPtr(false)); err != nil {
				t.Fatal(err)
			}
			for i, r := range regs {
				requireEnded(t, s, r.ID, reasonOf(i))
			}
			for i := range tt.registered {
				var revoked bool
				if err := s.db.QueryRow("SELECT revoked_at IS NOT NULL FROM credentials WHERE id = ?", creds[i]).Scan(&revoked); err != nil {
					t.Fatal(err)
				}
				if !revoked {
					t.Errorf("credential %d came back on demotion", i)
				}
			}
		})
	}
}

// TestOperatorRegistrationIsWoken (issue #2875): promotion takes the member's
// registration and the credential that held it; a registration the operator
// makes afterwards is a target and live like anyone's (the web client
// registers on any account; phones are ADR-016 A8, PR #2871).
func TestOperatorRegistrationIsWoken(t *testing.T) {
	f := newPushTargetFixture(t)
	ctx := context.Background()
	f.policy(t, schema.NotificationPolicyAll, false)
	owner, err := f.s.BootstrapOperatorWith(ctx, "owner1", BootstrapOptions{KeepExistingCredentials: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetRole(ctx, principalActor(owner.Principal.ID), owner.Principal.ID, f.dave.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	laptop := credentialOf(t, f.s, f.dave, "laptop")
	reg := registerPush(t, f.s, laptop, webPushTarget("-laptop"))
	putPrefs(t, f.s, laptop, schema.NotificationPreferencesV1{Policy: schema.NotificationPolicyAll, Muted: []int64{}})

	msg := f.post(t, f.ch.ID, f.frank, "hello @dave")
	if got := f.targets(t, f.ch.ID, msg); !slices.Equal(got, []string{reg.ID}) {
		t.Errorf("targets after the promotion = %v, want only the operator's new registration %s", got, reg.ID)
	}
	if live, err := f.s.PushRegistrationLive(ctx, reg.ID, notificationsT0); err != nil || !live {
		t.Errorf("the operator's registration live = %v, %v; want true", live, err)
	}
	if live, err := f.s.PushRegistrationLive(ctx, f.reg.ID, notificationsT0); err != nil || live {
		t.Errorf("the member's registration from before the promotion live = %v, %v; want false", live, err)
	}
	requireEnded(t, f.s, f.reg.ID, schema.PushRegistrationEndCredentialRevoked)
	var revoked bool
	if err := f.s.db.QueryRow("SELECT revoked_at IS NOT NULL FROM credentials WHERE id = ?", f.cred).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if !revoked {
		t.Error("the member's credential that held the registration was not revoked")
	}
}
