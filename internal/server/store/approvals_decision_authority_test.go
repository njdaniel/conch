package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// gatedApproval raises an approval in f.admin that gates disable_member
// (manage_members) on alice, requested by requester, with quorum.
func (f *aiAdminFixture) gatedApproval(t *testing.T, requester int64, quorum int) Approval {
	t.Helper()
	now := time.Now()
	action := schema.AdminActionV1{
		Action: schema.AdminActionDisableMember, Route: "POST /v1/principals/3/disable",
		Target:  &schema.AdminTargetV1{Kind: schema.AdminTargetPrincipal, ID: f.alice.ID, Name: f.alice.Name},
		AgentID: f.agent.ID, RequestedAt: schema.NewTimestamp(now),
	}
	data, _ := json.Marshal(action)
	a, err := f.s.CreateApproval(context.Background(), ApprovalParams{
		RequesterID: requester, ChannelID: f.admin.ID, Title: "t", Body: "b",
		Payload:  &schema.Payload{Schema: schema.AdminActionV1Name, Data: data},
		Options:  []schema.Option{{ID: "run", Label: "Run it", Kind: schema.OptionKindApprove}, {ID: "refuse", Label: "No", Kind: schema.OptionKindReject}},
		Deadline: now.Add(time.Hour), GraceDeadline: now.Add(2 * time.Hour), Quorum: quorum,
		AdminAction: &AdminActionRequest{Action: action, MaxPending: 8, Detail: "d"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// seatDecider puts id in the approval channel with the decide right.
func (f *aiAdminFixture) seatDecider(t *testing.T, id int64) {
	t.Helper()
	yes := true
	if _, err := f.s.PutChannelMember(context.Background(), "system", f.admin.ID, id, 0, &yes); err != nil {
		t.Fatal(err)
	}
}

// TestDecisionTimeAuthority covers the store rules of issue #2287, each in
// the deciding transaction.
func TestDecisionTimeAuthority(t *testing.T) {
	ctx := context.Background()

	t.Run("a decider without the action's permission is refused", func(t *testing.T) {
		f := newAIAdminFixture(t)
		f.seatDecider(t, f.alice.ID) // a member: manage_members is operator-only
		a := f.gatedApproval(t, f.agent.ID, 1)
		if _, _, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.alice.ID, "run", "x"); !errors.Is(err, ErrDecisionNeedsPermission) {
			t.Fatalf("alice's decision: err = %v, want ErrDecisionNeedsPermission", err)
		}
		f.seatDecider(t, f.op.ID) // an operator holds manage_members by default
		if _, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.op.ID, "run", "x"); err != nil || res == nil {
			t.Fatalf("operator's decision: res = %v, err = %v; want resolved", res, err)
		}
	})

	t.Run("an unregistered action fails closed", func(t *testing.T) {
		f := newAIAdminFixture(t)
		f.s.OnAdminActionPermission(func(string) (schema.Permission, bool) { return "", false })
		a := f.gatedApproval(t, f.agent.ID, 1)
		if _, _, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.owner.ID, "run", "x"); !errors.Is(err, ErrDecisionNeedsPermission) {
			t.Fatalf("owner's decision on an unmapped action: err = %v, want ErrDecisionNeedsPermission", err)
		}
	})

	t.Run("a gated approval's requester is always the door's agent, which never decides", func(t *testing.T) {
		// Today the store refuses a gated approval whose requester is not
		// the door's agent, and agents never decide: ErrSelfDecision is
		// defence in depth here, and carries the rule to the approval kinds
		// v2 adds (member link requests), where a human requests.
		f := newAIAdminFixture(t)
		now := time.Now()
		action := schema.AdminActionV1{
			Action: schema.AdminActionDisableMember, Route: "POST /v1/principals/3/disable",
			Target:  &schema.AdminTargetV1{Kind: schema.AdminTargetPrincipal, ID: f.alice.ID, Name: f.alice.Name},
			AgentID: f.agent.ID, RequestedAt: schema.NewTimestamp(now),
		}
		data, _ := json.Marshal(action)
		if _, err := f.s.CreateApproval(ctx, ApprovalParams{
			RequesterID: f.op.ID, ChannelID: f.admin.ID, Title: "t", Body: "b",
			Payload:  &schema.Payload{Schema: schema.AdminActionV1Name, Data: data},
			Options:  []schema.Option{{ID: "run", Label: "Run it", Kind: schema.OptionKindApprove}, {ID: "refuse", Label: "No", Kind: schema.OptionKindReject}},
			Deadline: now.Add(time.Hour), GraceDeadline: now.Add(2 * time.Hour), Quorum: 1,
			AdminAction: &AdminActionRequest{Action: action, MaxPending: 8, Detail: "d"},
		}); err == nil {
			t.Fatal("a gated approval requested by a human operator was created; want refused")
		}
		a := f.gatedApproval(t, f.agent.ID, 1)
		if _, _, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.agent.ID, "run", "x"); !errors.Is(err, ErrNoDecideRight) && !errors.Is(err, ErrNotFound) {
			t.Fatalf("the requesting agent's decision: err = %v, want refused", err)
		}
	})

	t.Run("a vote stops counting when its decider loses the permission", func(t *testing.T) {
		f := newAIAdminFixture(t)
		f.seatDecider(t, f.op.ID)
		a := f.gatedApproval(t, f.agent.ID, 2)
		if _, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.op.ID, "run", "x"); err != nil || res != nil {
			t.Fatalf("operator's first vote: res = %v, err = %v; want pending", res, err)
		}
		// The owner takes manage_members (and act_as_members, which needs it)
		// away from operators.
		doc, err := f.s.Permissions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.PutPermissions(ctx, f.ownerA, f.owner.ID, schema.PutPermissionsRequestV1{
			Revision: doc.Revision,
			Changes: []schema.PermissionChangeV1{
				{Permission: schema.PermActAsMembers, Role: schema.PermissionRoleOperator, Granted: false},
				{Permission: schema.PermManageMembers, Role: schema.PermissionRoleOperator, Granted: false},
			},
		}, time.Now()); err != nil {
			t.Fatalf("revoke operators' manage_members: %v", err)
		}
		if _, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.owner.ID, "run", "x"); err != nil || res != nil {
			t.Fatalf("owner's vote after the revoke: res = %v, err = %v; want still pending (the operator's vote no longer counts)", res, err)
		}
	})

	t.Run("an act-as credential decides only if its issuer could", func(t *testing.T) {
		f := newAIAdminFixture(t)
		f.seatDecider(t, f.op.ID)
		// An owner-issued credential (how approvers get CLI credentials) decides.
		a := f.gatedApproval(t, f.agent.ID, 1)
		byOwner, _, err := f.s.CreateCredential(ctx, f.ownerA, f.op.ID, "issued by the owner", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, res, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, byOwner.ID, time.Now), a.ID, f.op.ID, "run", "x"); err != nil || res == nil {
			t.Fatalf("decision with an owner-issued credential: res = %v, err = %v; want resolved", res, err)
		}
		// One issued by an operator who has since been disabled (and so holds
		// nothing) does not.
		quinn, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "quinn")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, quinn.ID, RoleOperator, nil); err != nil {
			t.Fatal(err)
		}
		b := f.gatedApproval(t, f.agent.ID, 1)
		byQuinn, _, err := f.s.CreateCredential(ctx, principalActor(quinn.ID), f.op.ID, "issued by quinn", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.db.ExecContext(ctx, "UPDATE principals SET disabled_at = ? WHERE id = ?", time.Now().UnixMilli(), quinn.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, byQuinn.ID, time.Now), b.ID, f.op.ID, "run", "x"); !errors.Is(err, ErrActAsDecision) {
			t.Fatalf("decision with a credential its now-powerless issuer made: err = %v, want ErrActAsDecision", err)
		}
		// A credential that predates provenance (no issuer) decides.
		legacy, _, err := f.s.CreateCredential(ctx, "system", f.op.ID, "legacy", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.db.ExecContext(ctx, "UPDATE credentials SET issued_by = NULL, self_made = 0 WHERE id = ?", legacy.ID); err != nil {
			t.Fatal(err)
		}
		if _, res, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, legacy.ID, time.Now), b.ID, f.op.ID, "run", "x"); err != nil || res == nil {
			t.Fatalf("decision with a legacy credential: res = %v, err = %v; want resolved", res, err)
		}
	})

	t.Run("a disabled owner's act-as credential no longer decides", func(t *testing.T) {
		f := newAIAdminFixture(t)
		f.seatDecider(t, f.op.ID)
		second, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "second-owner")
		if err != nil {
			t.Fatal(err)
		}
		yes := true
		if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, second.ID, RoleOperator, &yes); err != nil {
			t.Fatal(err)
		}
		cred, _, err := f.s.CreateCredential(ctx, principalActor(second.ID), f.op.ID, "issued by the second owner", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.db.ExecContext(ctx, "UPDATE principals SET disabled_at = ? WHERE id = ?", time.Now().UnixMilli(), second.ID); err != nil {
			t.Fatal(err)
		}
		a := f.gatedApproval(t, f.agent.ID, 1)
		if _, _, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, cred.ID, time.Now), a.ID, f.op.ID, "run", "x"); !errors.Is(err, ErrActAsDecision) {
			t.Fatalf("decision with a disabled owner's credential: err = %v, want ErrActAsDecision", err)
		}
	})

	t.Run("a sign-in link's credential is its maker's act-as", func(t *testing.T) {
		// The real path (security review of #2294): operator quinn makes a
		// sign-in link for member alice and redeems it; alice is later
		// promoted and seated; quinn is demoted. The redeemed credential
		// (issued_by NULL, the maker on the link) is quinn's act-as, and
		// quinn no longer holds manage_members, so it cannot decide.
		f := newAIAdminFixture(t)
		quinn, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "quinn")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, quinn.ID, RoleOperator, nil); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		link, err := f.s.CreateSignInLink(ctx, principalActor(quinn.ID), quinn.ID, f.alice.ID, schema.CreateSignInLinkRequestV1{}, now)
		if err != nil {
			t.Fatal(err)
		}
		redeemed, err := f.s.RedeemSignInLink(ctx, HashSignInLinkCode(link.Code), now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.alice.ID, RoleOperator, nil); err != nil {
			t.Fatal(err)
		}
		f.seatDecider(t, f.alice.ID)
		if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, quinn.ID, RoleMember, nil); err != nil {
			t.Fatal(err)
		}
		// The approval targets someone other than alice.
		save := f.alice
		f.alice = f.op
		a := f.gatedApproval(t, f.agent.ID, 1)
		f.alice = save
		if _, _, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, redeemed.Credential.ID, time.Now), a.ID, f.alice.ID, "run", "x"); !errors.Is(err, ErrActAsDecision) {
			t.Fatalf("decision with quinn's sign-in link credential after quinn's demotion: err = %v, want ErrActAsDecision", err)
		}
	})

	t.Run("an ordinary approval keeps today's rule", func(t *testing.T) {
		f := newAIAdminFixture(t)
		f.seatDecider(t, f.alice.ID)
		now := time.Now()
		a, err := f.s.CreateApproval(ctx, ApprovalParams{
			RequesterID: f.alice.ID, ChannelID: f.admin.ID, Title: "t", Body: "b",
			Options:  []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}},
			Deadline: now.Add(time.Hour), GraceDeadline: now.Add(2 * time.Hour), Quorum: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.alice.ID, "yes", "x"); err != nil || res == nil {
			t.Fatalf("a member deciding her own ordinary approval: res = %v, err = %v; want resolved", res, err)
		}
	})
}
