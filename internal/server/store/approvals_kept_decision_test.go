package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestKeptSignInDecisionNeedsRecentAuth pins ADR-012's phone amendment,
// decision B (issue #2855): a kept sign-in decides any approval, gated or
// ordinary, only while it holds a standing recent-auth proof. Any other
// credential decides as before, with or without a proof.
func TestKeptSignInDecisionNeedsRecentAuth(t *testing.T) {
	ctx := context.Background()
	type proof int
	const (
		noProof proof = iota
		standingProof
		expiredProof
	)
	for _, tt := range []struct {
		name    string
		kept    bool
		proof   proof
		noCred  bool // a member decision whose context names no credential
		gated   bool
		wantErr error
	}{
		{name: "kept without a proof, ordinary approval", kept: true, wantErr: ErrReauthRequired},
		{name: "kept without a proof, gated approval", kept: true, gated: true, wantErr: ErrReauthRequired},
		{name: "kept with a lapsed proof, ordinary approval", kept: true, proof: expiredProof, wantErr: ErrReauthRequired},
		{name: "kept with a lapsed proof, gated approval", kept: true, proof: expiredProof, gated: true, wantErr: ErrReauthRequired},
		{name: "kept with a standing proof, ordinary approval", kept: true, proof: standingProof},
		{name: "kept with a standing proof, gated approval", kept: true, proof: standingProof, gated: true},
		{name: "non-kept without a proof, ordinary approval"},
		{name: "non-kept without a proof, gated approval", gated: true},
		{name: "non-kept with a standing proof, ordinary approval", proof: standingProof},
		{name: "non-kept with a standing proof, gated approval", proof: standingProof, gated: true},
		// Fail closed: a caller that forgets to name the credential decides
		// nothing, so no new path can skip the checks above.
		{name: "no deciding credential, ordinary approval", noCred: true, wantErr: ErrNoDecidingCredential},
		{name: "no deciding credential, gated approval", noCred: true, gated: true, wantErr: ErrNoDecidingCredential},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAIAdminFixture(t)
			f.seatDecider(t, f.op.ID)
			now := time.Now()
			cred, _, err := f.s.CreateCredential(ctx, principalActor(f.op.ID), f.op.ID, "opal's own", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tt.kept {
				if _, err := f.s.db.ExecContext(ctx, "UPDATE credentials SET kept = 1, device_name = 'Phone', idle_ms = ? WHERE id = ?",
					(7 * 24 * time.Hour).Milliseconds(), cred.ID); err != nil {
					t.Fatal(err)
				}
			}
			switch tt.proof {
			case standingProof:
				err = setRecentAuthTx(ctx, f.s.db, cred.ID, now.Add(schema.RecentAuthLifetimeSeconds*time.Second))
			case expiredProof:
				err = setRecentAuthTx(ctx, f.s.db, cred.ID, now.Add(-time.Second))
			}
			if err != nil {
				t.Fatal(err)
			}
			var a Approval
			option := "yes"
			if tt.gated {
				a, option = f.gatedApproval(t, f.agent.ID, 1), "run"
			} else {
				a = f.ordinaryApproval(t, f.agent.ID)
			}
			decideCtx := ctx
			if !tt.noCred {
				decideCtx = WithDecidingCredential(ctx, cred.ID, func() time.Time { return now })
			}
			_, res, err := f.s.CastMemberDecision(decideCtx, a.ID, f.op.ID, option, "x")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) || res != nil {
					t.Fatalf("decision = %v, %v; want %v", res, err, tt.wantErr)
				}
				// Refused in the deciding transaction: nothing recorded.
				after, err := f.s.ApprovalByID(ctx, a.ID)
				if err != nil || after.State != schema.ApprovalStatePending {
					t.Fatalf("after refusal: state %s, %v; want pending", after.State, err)
				}
				for _, e := range allAuditEvents(t, f.s) {
					if e.Action == AuditDecisionCast && e.Subject == approvalSubject(a.ID) {
						t.Errorf("refused decision was audited as cast: %+v", e)
					}
				}
				return
			}
			if err != nil || res == nil {
				t.Fatalf("decision = %v, %v; want resolved", res, err)
			}
		})
	}
}
