package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The requester of a gated approval and the credentials they made for other
// people (issue #3162), over the real routes. The table over every gate is
// TestGatedApprovalSelfDecisionRefused, which rewrites the stored requester;
// here each request is raised the way a person raises it.

// requesterIssuedArm is an arm of TestGatedApprovalSelfDecisionRefused: rita,
// who may decide, decides with a credential the requester made for her. The
// requester could decide any other approval of the gate.
func requesterIssuedArm(requester func(t *testing.T, d *doorFixture) store.Principal) func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
	return func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
		t.Helper()
		ctx := context.Background()
		q := requester(t, d)
		if held, err := d.srv.store.Permitted(ctx, q.ID, row.perm); err != nil || !held {
			t.Fatalf("the requester holds %s = %v, %v; want held", row.perm, held, err)
		}
		d.setRequester(t, id, q.ID)
		_, tok := mustCredential(t, d.authFixture, q.ID, nil)
		cred, _ := d.issueOver(t, tok, rita.ID)
		_, _, err := d.srv.store.CastMemberDecision(store.WithDecidingCredential(ctx, cred, time.Now), id, rita.ID, row.approveOption(), "x")
		return err
	}
}

// selfDecisionFixture is a door fixture whose approval channel also takes
// member link requests and agent scope requests. mona and rita are operators
// and may decide there; only an owner may make member links, so mona has to
// ask for one as anybody else does.
type selfDecisionFixture struct {
	*doorFixture
	mona, rita       store.Principal
	monaTok, ritaTok string
}

func newSelfDecisionFixture(t *testing.T) *selfDecisionFixture {
	t.Helper()
	ctx := context.Background()
	f := &selfDecisionFixture{doorFixture: newDoorFixture(t, schema.PermManageMembers)}
	ch, yes := f.approvalCh.ID, true
	f.mona, f.rita = f.operator(t, "mona"), f.operator(t, "rita")
	_, f.monaTok = mustCredential(t, f.authFixture, f.mona.ID, nil)
	_, f.ritaTok = mustCredential(t, f.authFixture, f.rita.ID, nil)
	for _, p := range []store.Principal{f.mona, f.rita} {
		if _, err := f.srv.store.PutChannelMember(ctx, "system", ch, p.ID, 0, &yes); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.srv.store.PutJoinSettings(ctx, "system", 0, schema.PutJoinSettingsRequestV1{LinkRequestChannelID: &ch}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.PutAgentSettings(ctx, "system", schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &ch}); err != nil {
		t.Fatal(err)
	}
	doc, err := f.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.PutPermissions(ctx, auditPrincipal(f.root.ID), f.root.ID, schema.PutPermissionsRequestV1{
		Revision: doc.Revision,
		Changes: []schema.PermissionChangeV1{
			{Permission: schema.PermMakeMemberLinks, Role: schema.PermissionRoleMember},
			{Permission: schema.PermMakeMemberLinks, Role: schema.PermissionRoleOperator},
		},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return f
}

// askLink asks for a member link with tok.
func (f *selfDecisionFixture) askLink(t *testing.T, tok string) schema.MemberLinkRequestV1 {
	t.Helper()
	rec := f.do(t, "POST", "/v2/invites/requests", tok, `{"note":"for a friend"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("ask for a link = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.MemberLinkRequestV1](t, rec)
}

// askScope writes the first manifest of a new agent sponsor sponsors with
// tok, a credential of the sponsor's, and returns the held write's approval.
func (f *selfDecisionFixture) askScope(t *testing.T, sponsor int64, tok string) int64 {
	t.Helper()
	agent, err := f.srv.store.CreateAgentSponsoredAs(context.Background(), "system", "scoped-bot", sponsor)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", agent.ID), tok,
		`{"display_name":"bot","tier":"A","capabilities":["messages.read"]}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("a sponsor's first manifest = %d %s, want 202", rec.Code, rec.Body)
	}
	return decodeBody[schema.PutAgentManifestResponseV1](t, rec).ScopeRequest.ApprovalID
}

// cast decides approval id over REST with tok.
func (f *selfDecisionFixture) cast(t *testing.T, id int64, option, tok string) (code int, body string) {
	t.Helper()
	rec := f.do(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", id), tok, fmt.Sprintf(`{"option_id":%q,"reason":"ok"}`, option))
	return rec.Code, rec.Body.String()
}

// mustRefuse decides approval id with tok and wants the refusal that says
// says, with nothing decided and no decision in the trail.
func (f *selfDecisionFixture) mustRefuse(t *testing.T, id int64, option, tok, says string) {
	t.Helper()
	code, body := f.cast(t, id, option, tok)
	if code != http.StatusForbidden || !strings.Contains(body, string(schema.ErrorCodeDecisionNotPermitted)) || !strings.Contains(body, says) {
		t.Errorf("decision = %d %s; want 403 %s saying %q", code, body, schema.ErrorCodeDecisionNotPermitted, says)
	}
	if a, err := f.srv.store.ApprovalByID(context.Background(), id); err != nil || a.State != schema.ApprovalStatePending {
		t.Fatalf("after the refusal, approval = %+v, %v; want pending", a, err)
	}
	for _, e := range f.audit(t) {
		if e.Action == store.AuditDecisionCast && e.Subject == fmt.Sprintf("approval:%d", id) {
			t.Errorf("a refused decision is in the trail: %+v", e)
		}
	}
}

const (
	saysSelf  = "you requested this approval"
	saysActAs = "this sign-in was made for you by someone who could not approve this action"
)

// credentialPaths are the ways somebody holding tok comes to hold a
// credential of who: each returns its token.
var credentialPaths = []struct {
	name string
	get  func(t *testing.T, d *doorFixture, tok string, who int64) string
}{
	{"made directly", func(t *testing.T, d *doorFixture, tok string, who int64) string {
		_, out := d.issueOver(t, tok, who)
		return out
	}},
	{"through a third operator's", func(t *testing.T, d *doorFixture, tok string, who int64) string {
		_, xena := d.issueOver(t, tok, d.operator(t, "xena").ID)
		_, out := d.issueOver(t, xena, who)
		return out
	}},
}

// TestRequesterDecidesThroughACredentialTheyMade: mona, an operator, asks,
// and decides with a credential she stands behind for rita, who may decide.
// She is refused at every gate a person raises a request at, however many
// steps she took, and rita's own sign-in then decides.
//
// An AI administrator's action is not among them: its requester is always an
// agent, and no agent makes a credential for anybody (the last subtest).
func TestRequesterDecidesThroughACredentialTheyMade(t *testing.T) {
	gates := []struct {
		name, option string
		ask          func(t *testing.T, f *selfDecisionFixture) int64
	}{
		{"member link request", store.MemberLinkRequestApproveOption, func(t *testing.T, f *selfDecisionFixture) int64 {
			return f.askLink(t, f.monaTok).ApprovalID
		}},
		{"agent scope request", store.AgentScopeApproveOption, func(t *testing.T, f *selfDecisionFixture) int64 {
			return f.askScope(t, f.mona.ID, f.monaTok)
		}},
	}
	for _, g := range gates {
		for _, path := range credentialPaths {
			t.Run(g.name+"/"+path.name, func(t *testing.T) {
				f := newSelfDecisionFixture(t)
				id := g.ask(t, f)
				f.mustRefuse(t, id, g.option, f.monaTok, saysSelf)
				f.mustRefuse(t, id, g.option, path.get(t, f.doorFixture, f.monaTok, f.rita.ID), saysActAs)
				if code, body := f.cast(t, id, g.option, f.ritaTok); code != http.StatusOK {
					t.Errorf("rita's own decision = %d %s; want 200", code, body)
				}
			})
		}
	}
	t.Run("an agent makes no credential", func(t *testing.T) {
		f := newSelfDecisionFixture(t)
		rec := f.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", f.rita.ID), f.agentTok, `{"label":"x"}`)
		assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
	})
}

// TestScopeRequestRaisedThroughACredential: mona writes an agent's manifest
// with a credential she stands behind for nina, its sponsor. She decides it
// neither as herself nor with a credential she made for rita.
func TestScopeRequestRaisedThroughACredential(t *testing.T) {
	for _, path := range credentialPaths {
		t.Run(path.name, func(t *testing.T) {
			f := newSelfDecisionFixture(t)
			nina := f.operator(t, "nina")
			id := f.askScope(t, nina.ID, path.get(t, f.doorFixture, f.monaTok, nina.ID))
			f.mustRefuse(t, id, store.AgentScopeApproveOption, f.monaTok, saysSelf)
			_, forRita := f.issueOver(t, f.monaTok, f.rita.ID)
			f.mustRefuse(t, id, store.AgentScopeApproveOption, forRita, saysActAs)
			if code, body := f.cast(t, id, store.AgentScopeApproveOption, f.ritaTok); code != http.StatusOK {
				t.Errorf("rita's own decision = %d %s; want 200", code, body)
			}
		})
	}
}

// TestOrdinaryApprovalDecidedThroughACredential: an approval that gates
// nothing keeps its rule, whoever made the credential it is decided with.
func TestOrdinaryApprovalDecidedThroughACredential(t *testing.T) {
	f := newSelfDecisionFixture(t)
	_, forRita := f.issueOver(t, f.monaTok, f.rita.ID)
	for _, tc := range []struct{ name, tok string }{
		{"the requester", f.monaTok},
		{"a credential the requester made", forRita},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			a, err := f.srv.store.CreateApproval(context.Background(), store.ApprovalParams{
				RequesterID: f.mona.ID, ChannelID: f.approvalCh.ID, Title: "t", Body: "b",
				Options:  []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}},
				Deadline: now.Add(time.Hour), GraceDeadline: now.Add(2 * time.Hour), Quorum: 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			if code, body := f.cast(t, a.ID, "yes", tc.tok); code != http.StatusOK {
				t.Errorf("decision = %d %s; want 200", code, body)
			}
		})
	}
}

// TestRequesterCredentialFullChain is the rule 3 chain for issue #3162:
// request, notify, resolve, audit. mona asks for a member link and it is
// notified; she is refused as herself and through a credential she made for
// rita, and can claim nothing; rita decides with her own sign-in, which is
// notified; mona claims the link, approved by rita; and the trail holds one
// decision, rita's.
func TestRequesterCredentialFullChain(t *testing.T) {
	f := newSelfDecisionFixture(t)
	req := f.askLink(t, f.monaTok)
	f.waitNtfy(t, 1, "the request")
	claim := func() (int, string) {
		rec := f.do(t, "POST", fmt.Sprintf("/v2/invites/requests/%d/claim", req.ID), f.monaTok, "")
		return rec.Code, rec.Body.String()
	}

	_, forRita := f.issueOver(t, f.monaTok, f.rita.ID)
	f.mustRefuse(t, req.ApprovalID, store.MemberLinkRequestApproveOption, f.monaTok, saysSelf)
	f.mustRefuse(t, req.ApprovalID, store.MemberLinkRequestApproveOption, forRita, saysActAs)
	if code, body := claim(); code != http.StatusConflict {
		t.Fatalf("a claim before any decision = %d %s; want 409", code, body)
	}

	if code, body := f.cast(t, req.ApprovalID, store.MemberLinkRequestApproveOption, f.ritaTok); code != http.StatusOK {
		t.Fatalf("rita's own decision = %d %s", code, body)
	}
	f.waitNtfy(t, 2, "the resolution")
	if code, body := claim(); code != http.StatusOK {
		t.Fatalf("claim = %d %s", code, body)
	}

	var chain []string
	for _, e := range f.audit(t) {
		if e.Subject == fmt.Sprintf("approval:%d", req.ApprovalID) && e.Action != "notify_sent" {
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	mona, rita := " "+auditPrincipal(f.mona.ID), " "+auditPrincipal(f.rita.ID)
	want := []string{
		store.AuditApprovalCreated + mona,
		schema.AuditActionLinkRequested + mona,
		store.AuditDecisionCast + rita,
		store.AuditApprovalResolved + " system",
		schema.AuditActionLinkRequestClaimed + mona,
	}
	if !slices.Equal(chain, want) {
		t.Errorf("audit chain = %q, want %q", chain, want)
	}
}
