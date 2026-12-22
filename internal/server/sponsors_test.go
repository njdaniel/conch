package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Agent sponsors through the server (Permissions V2 B5d, issue #3148): the
// owner's reassignment route, the at-use refusal of an agent whose sponsor
// may not sponsor, and the full approval chain cut short by a sponsor's loss.

// promote makes p an operator, by root.
func promote(t *testing.T, f *authFixture, p store.Principal) {
	t.Helper()
	if _, err := f.srv.store.SetRole(context.Background(), auditPrincipal(f.root.ID), f.root.ID, p.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
}

func auditPrincipal(id int64) string { return fmt.Sprintf("principal:%d", id) }

// newOperator makes a person who is an operator, with a credential.
func newOperator(t *testing.T, f *authFixture, name string) (store.Principal, string) {
	t.Helper()
	ctx := context.Background()
	p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
	if err != nil {
		t.Fatal(err)
	}
	promote(t, f, p)
	_, tok, err := f.srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	return p, tok
}

// TestSponsorLossFullChain is the CLAUDE.md rule 3 chain for the sponsor
// pause (issue #3148; 03 §10: "the sponsor pause in permittedTx"): an AI
// administrator submits a gated door action, the approval is raised and
// notified, an owner decides it, and then the agent's sponsor is lost before
// the agent runs it. The agent is paused in that transaction, the run is
// refused, nothing runs, and the trail reads request, notify, decision,
// resolution, notify, the sponsor's change, the agent's disable and
// agent_paused_sponsor_lost, and no run. Every enabled owner is told.
func TestSponsorLossFullChain(t *testing.T) {
	for _, tt := range []struct {
		name string
		// lose loses the sponsor through its route and returns the audit
		// action that records the sponsor's own change.
		lose     func(t *testing.T, d *doorFixture, sponsor store.Principal) string
		cause    string
		reenable bool
	}{
		{"disabled", func(t *testing.T, d *doorFixture, sp store.Principal) string {
			if rec := d.do(t, "POST", d.disablePath(sp.ID), d.rootTok, ""); rec.Code != http.StatusOK {
				t.Fatalf("disable the sponsor = %d %s", rec.Code, rec.Body)
			}
			return "principal_disabled"
		}, store.SponsorLostDisabled, false},
		{"demoted", func(t *testing.T, d *doorFixture, sp store.Principal) string {
			rec := d.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/role", sp.ID), d.rootTok, `{"role":"member"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("demote the sponsor = %d %s", rec.Code, rec.Body)
			}
			return store.AuditPrincipalRoleChanged
		}, store.SponsorLostDemoted, false},
		{"hidden", func(t *testing.T, d *doorFixture, sp store.Principal) string {
			if rec := d.do(t, "POST", fmt.Sprintf("/v1/principals/%d/hide", sp.ID), d.rootTok, ""); rec.Code != http.StatusOK {
				t.Fatalf("hide the sponsor = %d %s", rec.Code, rec.Body)
			}
			return store.AuditPrincipalHidden
		}, store.SponsorLostHidden, false},
		{"disabled, then enabled again", func(t *testing.T, d *doorFixture, sp store.Principal) string {
			if rec := d.do(t, "POST", d.disablePath(sp.ID), d.rootTok, ""); rec.Code != http.StatusOK {
				t.Fatalf("disable the sponsor = %d %s", rec.Code, rec.Body)
			}
			return "principal_disabled"
		}, store.SponsorLostDisabled, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			d := newDoorFixture(t, schema.PermManageMembers)
			sponsor, _ := newOperator(t, d.authFixture, "sponsor-op")
			if _, err := d.srv.store.SetAgentSponsor(ctx, "system", 0, d.agent.ID, sponsor.ID); err != nil {
				t.Fatal(err)
			}

			// Request and notify.
			id := d.submitGated(t, submitBody(schema.AdminActionDisableMember, principalTarget(d.alice.ID), "", "alice asked to leave"))
			d.waitNtfy(t, 1, "approval request")
			// Resolve: an owner holding manage_members approves it.
			d.decide(t, id, "run")
			d.waitNtfy(t, 2, "approval resolution")

			// The sponsor is lost before the agent runs it.
			sponsorAction := tt.lose(t, d, sponsor)
			if p, _ := d.srv.store.PrincipalByID(ctx, d.agent.ID); p.DisabledAt == nil {
				t.Fatal("the agent was not paused with its sponsor's loss")
			}
			if tt.reenable {
				if rec := d.do(t, "POST", d.enablePath(sponsor.ID), d.rootTok, ""); rec.Code != http.StatusNoContent {
					t.Fatalf("enable the sponsor = %d %s", rec.Code, rec.Body)
				}
				if p, _ := d.srv.store.PrincipalByID(ctx, d.agent.ID); p.DisabledAt == nil {
					t.Fatal("enabling the sponsor enabled the agent")
				}
			}
			if rec := d.run(t, id, d.agentTok); rec.Code != http.StatusUnauthorized {
				t.Fatalf("run after the sponsor's loss = %d %s, want 401: the paused agent's credential is revoked", rec.Code, rec.Body)
			}
			if p, _ := d.srv.store.PrincipalByID(ctx, d.alice.ID); p.DisabledAt != nil {
				t.Fatal("alice was disabled: the approved action ran")
			}

			agentA, rootA := auditPrincipal(d.agent.ID), auditPrincipal(d.root.ID)
			approval := fmt.Sprintf("approval:%d", id)
			// The trail from the request on: the sponsor's promotion
			// before it is set-up, not part of the chain.
			var chain []string
			started := false
			for _, e := range d.audit(t) {
				started = started || (e.Subject == approval && e.Action == store.AuditApprovalCreated)
				if !started {
					continue
				}
				switch {
				case e.Subject == approval && (e.Action == store.AuditApprovalCreated || e.Action == store.AuditAdminActionRequested ||
					e.Action == "notify_sent" || e.Action == store.AuditDecisionCast || e.Action == store.AuditApprovalResolved ||
					e.Action == store.AuditAdminActionRan || e.Action == store.AuditAdminActionRefused):
					chain = append(chain, e.Action+" "+e.Actor)
				case e.Subject == auditPrincipal(sponsor.ID) && e.Action == sponsorAction:
					chain = append(chain, "sponsor "+e.Action+" "+e.Actor)
				case e.Subject == agentA && (e.Action == "principal_disabled" || e.Action == "principal_enabled"):
					chain = append(chain, "agent "+e.Action+" "+e.Actor)
				case e.Subject == agentA && e.Action == schema.AuditActionAgentPausedSponsorLost:
					chain = append(chain, "agent "+e.Action+" "+e.Actor+" "+e.Detail)
				}
			}
			want := []string{
				store.AuditApprovalCreated + " " + agentA,
				store.AuditAdminActionRequested + " " + agentA,
				"notify_sent system",
				store.AuditDecisionCast + " " + rootA,
				store.AuditApprovalResolved + " system",
				"notify_sent system",
				"sponsor " + sponsorAction + " " + rootA,
				"agent principal_disabled " + rootA,
				"agent " + schema.AuditActionAgentPausedSponsorLost + " " + rootA + " sponsor=" + auditPrincipal(sponsor.ID) + " cause=" + tt.cause,
			}
			if strings.Join(chain, "|") != strings.Join(want, "|") {
				t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
			}

			// The owner is told, naming the agent.
			rec := d.do(t, "GET", "/v1/notices/mine", d.rootTok, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("notices = %d %s", rec.Code, rec.Body)
			}
			notices := decodeBody[schema.ListAccountNoticesResponseV1](t, rec)
			var told bool
			for _, n := range notices.Notices {
				if n.Kind == schema.AccountNoticeKindAgentPausedSponsorLost && n.AgentName == d.agent.Name {
					told = true
				}
			}
			if !told {
				t.Errorf("root's notices %+v do not tell of the paused agent", notices.Notices)
			}

			// Enabling the agent: refused while its sponsor may not sponsor;
			// once the sponsor may again (re-enabled) or another sponsor is
			// set, only an owner enables it.
			rec = d.do(t, "POST", d.enablePath(d.agent.ID), d.rootTok, "")
			if !tt.reenable {
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), schema.ErrorCodeSponsorNotEligible) {
					t.Fatalf("enable the agent of a lost sponsor = %d %s, want 409 %s", rec.Code, rec.Body, schema.ErrorCodeSponsorNotEligible)
				}
				return
			}
			if rec.Code != http.StatusNoContent {
				t.Fatalf("an owner enables the agent of a re-enabled sponsor = %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// TestPutAgentSponsorRoute is rule 5 at the route: an owner moves an agent's
// sponsor; an operator, a member, the sponsor itself and an agent are
// refused; the answer is the agent's admin record.
func TestPutAgentSponsorRoute(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name     string
		token    func(f *authFixture, op string) string
		target   func(f *authFixture) int64
		sponsor  func(f *authFixture, op store.Principal) int64
		code     int
		errCode  string
		reassign bool
	}{
		{"an owner", func(f *authFixture, _ string) string { return f.rootTok },
			func(f *authFixture) int64 { return f.bot.ID }, func(_ *authFixture, op store.Principal) int64 { return op.ID },
			http.StatusOK, "", true},
		{"an operator, the agent's sponsor", func(_ *authFixture, op string) string { return op },
			func(f *authFixture) int64 { return f.bot.ID }, func(_ *authFixture, op store.Principal) int64 { return op.ID },
			http.StatusForbidden, "forbidden", false},
		{"a member", func(f *authFixture, _ string) string { return f.aliceTok },
			func(f *authFixture) int64 { return f.bot.ID }, func(_ *authFixture, op store.Principal) int64 { return op.ID },
			http.StatusForbidden, "forbidden", false},
		{"an agent", func(f *authFixture, _ string) string { return f.botTok },
			func(f *authFixture) int64 { return f.bot.ID }, func(_ *authFixture, op store.Principal) int64 { return op.ID },
			http.StatusForbidden, "forbidden", false},
		{"no credential", func(*authFixture, string) string { return "" },
			func(f *authFixture) int64 { return f.bot.ID }, func(_ *authFixture, op store.Principal) int64 { return op.ID },
			http.StatusUnauthorized, "", false},
		{"a member as sponsor", func(f *authFixture, _ string) string { return f.rootTok },
			func(f *authFixture) int64 { return f.bot.ID }, func(f *authFixture, _ store.Principal) int64 { return f.alice.ID },
			http.StatusConflict, schema.ErrorCodeSponsorNotEligible, false},
		{"an id with no principal as sponsor", func(f *authFixture, _ string) string { return f.rootTok },
			func(f *authFixture) int64 { return f.bot.ID }, func(*authFixture, store.Principal) int64 { return 9999 },
			http.StatusConflict, schema.ErrorCodeSponsorNotEligible, false},
		{"a person as target", func(f *authFixture, _ string) string { return f.rootTok },
			func(f *authFixture) int64 { return f.alice.ID }, func(_ *authFixture, op store.Principal) int64 { return op.ID },
			http.StatusBadRequest, "invalid_request", false},
		{"no such target", func(f *authFixture, _ string) string { return f.rootTok },
			func(*authFixture) int64 { return 9999 }, func(_ *authFixture, op store.Principal) int64 { return op.ID },
			http.StatusNotFound, "principal_not_found", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			op, opTok := newOperator(t, f, "sponsor-op")
			// The operator sponsors the bot, so "the sponsor itself" is one.
			if tt.name == "an operator, the agent's sponsor" {
				if _, err := f.srv.store.SetAgentSponsor(ctx, "system", 0, f.bot.ID, op.ID); err != nil {
					t.Fatal(err)
				}
			}
			before, _, _ := f.srv.store.AgentSponsor(ctx, f.bot.ID)
			body := fmt.Sprintf(`{"sponsor_id":%d}`, tt.sponsor(f, op))
			rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/sponsor", tt.target(f)), tt.token(f, opTok), body)
			if rec.Code != tt.code || (tt.errCode != "" && !strings.Contains(rec.Body.String(), `"`+tt.errCode+`"`)) {
				t.Fatalf("PUT sponsor = %d %s, want %d %s", rec.Code, rec.Body, tt.code, tt.errCode)
			}
			after, _, _ := f.srv.store.AgentSponsor(ctx, f.bot.ID)
			if !tt.reassign {
				if after != before {
					t.Errorf("a refused move changed the sponsor %d -> %d", before, after)
				}
				return
			}
			resp := decodeBody[schema.PutAgentSponsorResponseV1](t, rec)
			if resp.Principal.ID != f.bot.ID || resp.Principal.SponsorID == nil || *resp.Principal.SponsorID != op.ID || after != op.ID {
				t.Errorf("answer %+v, stored %d; want the bot sponsored by %d", resp.Principal, after, op.ID)
			}
		})
	}
	t.Run("an agent's refusal is audited", func(t *testing.T) {
		f := newAuthFixture(t, AuthRequired)
		rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/sponsor", f.bot.ID), f.botTok, `{"sponsor_id":1}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent PUT = %d", rec.Code)
		}
		var found bool
		for _, e := range f.audit(t) {
			if e.Action == "access_denied" && e.Actor == auditPrincipal(f.bot.ID) && strings.Contains(e.Detail, "reason="+denyAgentSponsor) {
				found = true
			}
		}
		if !found {
			t.Error("the agent's refusal was not audited with its reason")
		}
	})
}

// TestAgentRefusedAtUseWhenSponsorIneligible is rule 7 at the server: with
// the pause skipped (the store edited directly), an agent whose sponsor may
// not sponsor is refused at the REST gate (agentManifestCheck) and at the
// MCP gate (agentScope), audited sponsor_ceiling.
func TestAgentRefusedAtUseWhenSponsorIneligible(t *testing.T) {
	ctx := context.Background()
	f := newAuthFixture(t, AuthRequired)
	op, _ := newOperator(t, f, "sponsor-op")
	if _, err := f.srv.store.SetAgentSponsor(ctx, "system", 0, f.bot.ID, op.ID); err != nil {
		t.Fatal(err)
	}
	post := func() int {
		return f.do(t, "POST", "/v1/channels/general/messages", f.botTok, `{"body":"hello"}`).Code
	}
	if code := post(); code != http.StatusCreated {
		t.Fatalf("before: the bot posts = %d, want 201", code)
	}
	if _, serr := f.srv.newAgentScope(ctx, mcpIdentity{principalID: f.bot.ID}, "read_channel"); serr != nil {
		t.Fatalf("before: MCP scope = %v", serr)
	}
	path, ok := testDBPaths.Load(f.srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("UPDATE principals SET role = 'member' WHERE id = ?", op.ID); err != nil {
		t.Fatal(err)
	}
	if code := post(); code != http.StatusForbidden {
		t.Errorf("after: the bot posts = %d, want 403", code)
	}
	if _, serr := f.srv.newAgentScope(ctx, mcpIdentity{principalID: f.bot.ID}, "read_channel"); serr != errForbidden {
		t.Errorf("after: MCP scope = %v, want forbidden", serr)
	}
	var denials int
	for _, e := range f.audit(t) {
		if e.Action == "access_denied" && e.Actor == auditPrincipal(f.bot.ID) && strings.Contains(e.Detail, "reason="+schema.AccessDeniedReasonSponsorCeiling) {
			denials++
		}
	}
	if denials < 2 {
		t.Errorf("sponsor_ceiling denials audited = %d, want one for each gate", denials)
	}
	if p, _ := f.srv.store.PrincipalByID(ctx, f.bot.ID); p.DisabledAt != nil {
		t.Error("the bot was paused; the at-use check is what must refuse it")
	}
}

// TestSponsorHiddenFromAgents: the principal list an agent reads, through
// the admin door, carries no sponsor_id; an operator's does.
func TestSponsorHiddenFromAgents(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	rows := []schema.PrincipalAdminV1{{ID: f.bot.ID, Kind: schema.PrincipalAgent, SponsorID: &f.root.ID}}
	for _, tt := range []struct {
		name   string
		caller store.Principal
		want   bool
	}{
		{"an operator", f.root, true},
		{"an agent", f.bot, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := http.NewRequestWithContext(withCaller(context.Background(), tt.caller), "GET", "/v1/principals", nil)
			in := append([]schema.PrincipalAdminV1(nil), rows...)
			got := f.srv.sponsorsForCaller(r, in...)
			if (got[0].SponsorID != nil) != tt.want {
				t.Errorf("sponsor_id shown = %v, want %v", got[0].SponsorID != nil, tt.want)
			}
		})
	}
}

// TestCreateAgentSponsoredByCreator: POST /v0/principals sponsors the
// agent by its creator; an owner's agent is the owner's, and the principal
// list says so.
func TestCreateAgentSponsoredByCreator(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	rec := f.do(t, "POST", "/v0/principals", f.rootTok, `{"kind":"agent","name":"made"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	made := decodeBody[schema.CreatePrincipalResponse](t, rec).Principal
	rec = f.do(t, "GET", "/v1/principals?kind=agent", f.rootTok, "")
	list := decodeBody[schema.ListPrincipalsResponseV1](t, rec)
	for _, p := range list.Principals {
		if p.ID == made.ID && (p.SponsorID == nil || *p.SponsorID != f.root.ID) {
			t.Errorf("listed sponsor_id = %v, want %d", p.SponsorID, f.root.ID)
		}
	}
}
