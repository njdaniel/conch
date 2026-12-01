package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestDecisionTimeAuthorityFullChain is the rule 3 chain for issue #2287:
// request -> notify -> resolve -> audit, with the decision-time authority
// checks in the deciding transaction.
//
// An AI administrator granted change_server_settings submits the gated
// set_join_settings. opal, an operator seated in the approval channel with
// the decide right, does not hold change_server_settings (operators don't, by
// default) and is refused: approving must not let her do indirectly what she
// cannot do directly. The owner then grants operators change_server_settings;
// a credential the owner issued for opal (act-as) is still refused, because a
// decision is the decider's own act. opal's own credential decides, the
// approval resolves, the agent runs it once, and the trail shows only opal's
// counted decision.
func TestDecisionTimeAuthorityFullChain(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermChangeServerSettings)

	opal, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "opal")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.ExecContext(ctx, "UPDATE principals SET role = 'operator' WHERE id = ?", opal.ID); err != nil {
		t.Fatal(err)
	}
	_, opalTok, err := d.srv.store.CreateCredential(ctx, "system", opal.ID, "own", nil)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := d.srv.store.PutChannelMember(ctx, "system", d.approvalCh.ID, opal.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}

	// Request and notify.
	id := d.submitGated(t, submitBody(schema.AdminActionSetJoinSettings, nil, `{"joining_paused":true}`, "pause joining overnight"))
	d.waitNtfy(t, 1, "approval request")
	decide := fmt.Sprintf("/v1/approvals/%d/decisions", id)
	approve := `{"option_id":"run","reason":"ok"}`

	// opal holds the decide right but not change_server_settings: refused,
	// and the approval stays pending.
	assertErrorBody(t, d.do(t, "POST", decide, opalTok, approve), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if a, err := d.srv.store.ApprovalByID(ctx, id); err != nil || a.State != schema.ApprovalStatePending {
		t.Fatalf("after opal's refused decision, approval = %+v, %v; want pending", a, err)
	}

	// The owner grants operators change_server_settings.
	doc, err := d.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.store.PutPermissions(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.root.ID, schema.PutPermissionsRequestV1{
		Revision: doc.Revision,
		Changes:  []schema.PermissionChangeV1{{Permission: schema.PermChangeServerSettings, Role: schema.PermissionRoleOperator, Granted: true}},
	}, time.Now()); err != nil {
		t.Fatalf("grant operators change_server_settings: %v", err)
	}

	// A credential the owner issued for opal (act-as) is refused, even now
	// that opal holds the permission.
	rec := d.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", opal.ID), d.rootTok, `{"label":"issued for opal"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("owner issues a credential for opal = %d %s", rec.Code, rec.Body)
	}
	actAsTok := decodeBody[schema.CreateCredentialResponseV1](t, rec).Token
	assertErrorBody(t, d.do(t, "POST", decide, actAsTok, approve), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)

	// opal's own credential decides; quorum 1 resolves.
	rec = d.do(t, "POST", decide, opalTok, approve)
	if rec.Code != http.StatusOK {
		t.Fatalf("opal's own decision = %d %s", rec.Code, rec.Body)
	}
	if resp := decodeBody[schema.CastDecisionResponseV1](t, rec); resp.State != schema.ApprovalStateResolved {
		t.Fatalf("state = %s, want resolved", resp.State)
	}
	d.waitNtfy(t, 2, "approval resolution")

	// The agent runs it once.
	if rec := d.run(t, id, d.agentTok); rec.Code != http.StatusOK {
		t.Fatalf("run = %d %s", rec.Code, rec.Body)
	}

	// Audit: created -> opal's counted decision -> resolved; the two refused
	// attempts wrote no decision.
	var chain []string
	for _, e := range d.audit(t) {
		if e.Subject != fmt.Sprintf("approval:%d", id) {
			continue
		}
		switch e.Action {
		case store.AuditApprovalCreated, store.AuditDecisionCast, store.AuditApprovalResolved:
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	want := []string{
		store.AuditApprovalCreated + " " + fmt.Sprintf("principal:%d", d.agent.ID),
		store.AuditDecisionCast + " " + fmt.Sprintf("principal:%d", opal.ID),
		store.AuditApprovalResolved + " system",
	}
	if strings.Join(chain, "|") != strings.Join(want, "|") {
		t.Errorf("audit chain = %q, want %q", chain, want)
	}
}
