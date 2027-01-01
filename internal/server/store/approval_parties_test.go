package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestGatedDecisionThroughAPartysCredential: opal, an operator who may
// decide, decides with a credential somebody else stands behind. It decides
// nothing when one of them is the requester (issue #3162), at any number of
// steps, unless that requester is an owner. quinn and xena are operators and
// hold the gate's permission throughout, so only the party rule refuses.
func TestGatedDecisionThroughAPartysCredential(t *testing.T) {
	// issue makes a credential of holder's as maker, acting with the
	// credential made with (0: a sign-in of the maker's own).
	issue := func(t *testing.T, f *aiAdminFixture, maker, holder Principal, with int64) int64 {
		t.Helper()
		ctx := context.Background()
		if with != 0 {
			ctx = WithActingCredential(ctx, with)
		}
		c, _, err := f.s.CreateCredential(ctx, principalActor(maker.ID), holder.ID, "issued", nil)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	type people struct{ owner, op, quinn, xena Principal }
	tests := []struct {
		name      string
		requester func(p people) int64
		cred      func(t *testing.T, f *aiAdminFixture, p people) int64
		ordinary  bool
		want      error // nil: resolves
	}{
		{name: "the requester made it", want: ErrActAsDecision,
			requester: func(p people) int64 { return p.quinn.ID },
			cred:      func(t *testing.T, f *aiAdminFixture, p people) int64 { return issue(t, f, p.quinn, p.op, 0) }},
		{name: "the requester made it through another operator's", want: ErrActAsDecision,
			requester: func(p people) int64 { return p.quinn.ID },
			cred: func(t *testing.T, f *aiAdminFixture, p people) int64 {
				return issue(t, f, p.xena, p.op, issue(t, f, p.quinn, p.xena, 0))
			}},
		{name: "the requester made it and the holder made another with it", want: ErrActAsDecision,
			requester: func(p people) int64 { return p.quinn.ID },
			cred: func(t *testing.T, f *aiAdminFixture, p people) int64 {
				return issue(t, f, p.op, p.op, issue(t, f, p.quinn, p.op, 0))
			}},
		{name: "an owner stands between the requester and it", want: ErrActAsDecision,
			requester: func(p people) int64 { return p.quinn.ID },
			cred: func(t *testing.T, f *aiAdminFixture, p people) int64 {
				// xena was made an owner after quinn made her credential.
				id := issue(t, f, p.quinn, p.xena, 0)
				if _, err := f.s.db.Exec("UPDATE principals SET owner = 1 WHERE id = ?", p.xena.ID); err != nil {
					t.Fatal(err)
				}
				return issue(t, f, p.xena, p.op, id)
			}},
		{name: "the requester made it and is an owner",
			requester: func(p people) int64 { return p.owner.ID },
			cred:      func(t *testing.T, f *aiAdminFixture, p people) int64 { return issue(t, f, p.owner, p.op, 0) }},
		{name: "an operator who is no party made it",
			requester: func(p people) int64 { return p.quinn.ID },
			cred:      func(t *testing.T, f *aiAdminFixture, p people) int64 { return issue(t, f, p.xena, p.op, 0) }},
		{name: "the requester made it, on an ordinary approval", ordinary: true,
			requester: func(p people) int64 { return p.quinn.ID },
			cred:      func(t *testing.T, f *aiAdminFixture, p people) int64 { return issue(t, f, p.quinn, p.op, 0) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newAIAdminFixture(t)
			f.seatDecider(t, f.op.ID)
			p := people{owner: f.owner, op: f.op}
			for _, x := range []struct {
				name string
				to   *Principal
			}{{"quinn", &p.quinn}, {"xena", &p.xena}} {
				made, err := f.s.CreatePrincipal(ctx, PrincipalHuman, x.name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, made.ID, RoleOperator, nil); err != nil {
					t.Fatal(err)
				}
				*x.to = made
			}
			a := f.gatedApproval(t, f.agent.ID, 1)
			// The door's requester is its agent; the row is rewritten to a
			// person, as TestGatedApprovalSelfDecisionRefused does.
			if _, err := f.s.db.Exec("UPDATE approvals SET requester_id = ? WHERE id = ?", tc.requester(p), a.ID); err != nil {
				t.Fatal(err)
			}
			if tc.ordinary {
				if _, err := f.s.db.Exec("DELETE FROM admin_actions WHERE approval_id = ?", a.ID); err != nil {
					t.Fatal(err)
				}
			}
			_, res, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, tc.cred(t, f, p), time.Now), a.ID, f.op.ID, "run", "x")
			if tc.want == nil {
				if err != nil || res == nil {
					t.Fatalf("decision: res = %v, err = %v; want resolved", res, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("decision: err = %v, want %v", err, tc.want)
			}
			if got, err := f.s.ApprovalByID(ctx, a.ID); err != nil || got.State != schema.ApprovalStatePending {
				t.Errorf("after the refusal, approval = %+v, %v; want pending", got, err)
			}
		})
	}
}

// TestApprovalPartiesHoldTheRequester: the requester is a party whatever the
// gate says, and is listed once.
func TestApprovalPartiesHoldTheRequester(t *testing.T) {
	f := newAIAdminFixture(t)
	a := f.gatedApproval(t, f.agent.ID, 1)
	got, err := f.s.approvalPartiesTx(context.Background(), f.s.db, a)
	if err != nil || !slices.Equal(got, []int64{f.agent.ID}) {
		t.Errorf("parties = %v, %v; want the requester %d alone", got, err, f.agent.ID)
	}
}
