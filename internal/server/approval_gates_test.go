package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestAdminActionDecisionPermission pins the admin_actions gate's resolver
// (issue #2672): every catalog action resolves to its entry's
// operatorPermission, which for the account-recovery actions is
// act_as_members and not the manage_members the agent holds; an action
// outside the catalog resolves to nothing, which the store refuses.
func TestAdminActionDecisionPermission(t *testing.T) {
	for _, e := range adminCatalog {
		t.Run(string(e.action), func(t *testing.T) {
			got, ok := adminActionDecisionPermission(string(e.action))
			if !ok || got != e.operatorPermission() || !got.Valid() {
				t.Errorf("resolves to %q, %v; want %q, true", got, ok, e.operatorPermission())
			}
		})
	}
	for _, a := range []schema.AdminAction{schema.AdminActionListRecoveryRequests, schema.AdminActionIssueRecoveryResetLink} {
		if got, _ := adminActionDecisionPermission(string(a)); got != schema.PermActAsMembers {
			t.Errorf("%s resolves to %q, want %q (its decision permission, not the agent's)", a, got, schema.PermActAsMembers)
		}
	}
	if got, ok := adminActionDecisionPermission("no_such_action"); ok || got != "" {
		t.Errorf("an unknown action resolves to %q, %v; want nothing", got, ok)
	}
}

// gateRow is one row of TestGatedApprovalSelfDecisionRefused: a kind of
// gated approval, the gate table that links it, the permission its decider
// needs, the permissions that take that one from operators (dependents
// first), how to raise one, and the id of its approving option ("run" when
// empty).
type gateRow struct {
	name   string
	table  string
	perm   schema.Permission
	cut    []schema.Permission
	raise  func(t *testing.T, d *doorFixture) int64
	option string
	// sponsor, for a gate whose parties include an agent's sponsor (issue
	// #3151), makes the sponsor stand alone on approval id (no longer its
	// requester) and returns them, a decider in the approval channel: the
	// row then has the arm "the sponsor standing alone".
	sponsor func(t *testing.T, d *doorFixture, id int64, requester store.Principal) store.Principal
}

// approveOption is the row's approving option.
func (r gateRow) approveOption() string {
	if r.option == "" {
		return "run"
	}
	return r.option
}

var gateRows = []gateRow{
	{
		name: "admin_actions disable_member", table: "admin_actions", perm: schema.PermManageMembers,
		cut: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
		raise: func(t *testing.T, d *doorFixture) int64 {
			return d.submitGated(t, submitBody(schema.AdminActionDisableMember, principalTarget(d.alice.ID), "", "off-boarding"))
		},
	},
	{
		// The account-recovery row (§3.9): its decision permission differs
		// from the agent's, so a resolver returning a fixed permission, or
		// the agent's, fails here. The decider without it still holds
		// manage_members.
		name: "admin_actions list_recovery_requests", table: "admin_actions", perm: schema.PermActAsMembers,
		cut: []schema.Permission{schema.PermActAsMembers},
		raise: func(t *testing.T, d *doorFixture) int64 {
			return d.submitGated(t, submitBody(schema.AdminActionListRecoveryRequests, nil, "", "check the queue"))
		},
	},
	{
		// Member link requests (issue #2949): a braked member asks, in the
		// approval channel named as the link-request channel.
		name: "member_link_requests", table: "member_link_requests", perm: schema.PermManageMembers,
		cut:    []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
		option: store.MemberLinkRequestApproveOption,
		raise: func(t *testing.T, d *doorFixture) int64 {
			return raiseLinkRequest(t, d.authFixture, d.approvalCh.ID, "bea")
		},
	},
	{
		// Agent scope requests (issue #3151): an operator sponsoring an
		// agent widens its manifest, held in the approval channel named as
		// the agent-scope approval channel.
		name: "agent_scope_requests", table: "agent_scope_requests", perm: schema.PermManageMembers,
		cut:    []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
		option: store.AgentScopeApproveOption,
		raise: func(t *testing.T, d *doorFixture) int64 {
			return raiseScopeRequest(t, d, "sam").ApprovalID
		},
		sponsor: func(t *testing.T, d *doorFixture, id int64, requester store.Principal) store.Principal {
			t.Helper()
			ctx := context.Background()
			r, err := d.srv.store.AgentScopeRequestByApproval(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			// The stored writer becomes rita, on the approval and on the
			// request, so the sponsor is a party by sponsorship only. The
			// credential the request came with is not rita's, so it goes too.
			d.setRequester(t, id, requester.ID)
			if _, err := d.db.ExecContext(ctx, "UPDATE agent_scope_requests SET requested_by = ?, credential_id = 0 WHERE approval_id = ?", requester.ID, id); err != nil {
				t.Fatal(err)
			}
			sponsor, err := d.srv.store.PrincipalByID(ctx, r.SponsorID)
			if err != nil {
				t.Fatal(err)
			}
			yes := true
			if _, err := d.srv.store.PutChannelMember(ctx, "system", d.approvalCh.ID, sponsor.ID, 0, &yes); err != nil {
				t.Fatal(err)
			}
			return sponsor
		},
	},
}

// raiseScopeRequest names the door fixture's approval channel the
// agent-scope approval channel, makes an operator named name and an agent
// it sponsors, and has the operator write the agent's first manifest over
// REST: held, 202. It returns the request.
func raiseScopeRequest(t *testing.T, d *doorFixture, name string) schema.AgentScopeRequestV1 {
	t.Helper()
	ctx := context.Background()
	ch := d.approvalCh.ID
	if _, err := d.srv.store.PutAgentSettings(ctx, "system", schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &ch}); err != nil {
		t.Fatalf("name the agent-scope channel: %v", err)
	}
	p, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
	if err != nil {
		t.Fatal(err)
	}
	promote(t, d.authFixture, p)
	_, tok := mustCredential(t, d.authFixture, p.ID, nil)
	agent, err := d.srv.store.CreateAgentSponsoredAs(ctx, "system", name+"-bot", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec := d.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", agent.ID), tok,
		`{"display_name":"bot","tier":"A","capabilities":["messages.read"]}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("the sponsor's first manifest = %d %s, want 202", rec.Code, rec.Body)
	}
	got := decodeBody[schema.PutAgentManifestResponseV1](t, rec)
	if got.ScopeRequest == nil {
		t.Fatalf("202 with no request: %s", rec.Body)
	}
	return *got.ScopeRequest
}

// raiseLinkRequest names channelID the link-request channel, makes a member
// named name whose may_invite brake root turned off, and has them ask for a
// link over REST. It returns the request's approval.
func raiseLinkRequest(t *testing.T, f *authFixture, channelID int64, name string) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := f.srv.store.PutJoinSettings(ctx, "system", 0, schema.PutJoinSettingsRequestV1{LinkRequestChannelID: &channelID}); err != nil {
		t.Fatalf("name the link-request channel: %v", err)
	}
	p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.SetMayInvite(ctx, fmt.Sprintf("principal:%d", f.root.ID), p.ID, false); err != nil {
		t.Fatal(err)
	}
	_, tok := mustCredential(t, f, p.ID, nil)
	rec := f.do(t, "POST", "/v2/invites/requests", tok, `{"note":"for a friend"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("request = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.MemberLinkRequestV1](t, rec).ApprovalID
}

// ownDecidingCredential is a context naming a credential of id's that no
// one else issued (the host's), as a member decision must name one
// (store.ErrNoDecidingCredential).
func ownDecidingCredential(t *testing.T, d *doorFixture, id int64) context.Context {
	t.Helper()
	ctx := context.Background()
	cred, _, err := d.srv.store.CreateCredential(ctx, "system", id, "own", nil)
	if err != nil {
		t.Fatal(err)
	}
	return store.WithDecidingCredential(ctx, cred.ID, time.Now)
}

// credentialChain makes rita a credential over REST, starting from tok, the
// token of whoever stands behind it, and returns its id (issue #3415).
type credentialChain func(t *testing.T, d *doorFixture, tok string, rita store.Principal) int64

// credentialChains are the ways a credential somebody made for rita can be
// turned into one whose immediate issuer is somebody else, or rita.
var credentialChains = map[string]credentialChain{
	"re-issued through itself": func(t *testing.T, d *doorFixture, tok string, rita store.Principal) int64 {
		_, ritaTok := d.issueOver(t, tok, rita.ID)
		id, _ := d.issueOver(t, ritaTok, rita.ID)
		return id
	},
	"rotated through itself": func(t *testing.T, d *doorFixture, tok string, rita store.Principal) int64 {
		first, ritaTok := d.issueOver(t, tok, rita.ID)
		id := d.rotateOver(t, ritaTok, first)
		return id
	},
	"through a third operator's": func(t *testing.T, d *doorFixture, tok string, rita store.Principal) int64 {
		_, xenaTok := d.issueOver(t, tok, d.operator(t, "xena").ID)
		id, _ := d.issueOver(t, xenaTok, rita.ID)
		return id
	},
	"two steps in a row": func(t *testing.T, d *doorFixture, tok string, rita store.Principal) int64 {
		_, xenaTok := d.issueOver(t, tok, d.operator(t, "xena").ID)
		second, ritaTok := d.issueOver(t, xenaTok, rita.ID)
		id := d.rotateOver(t, ritaTok, second)
		return id
	},
}

// lesserIssuerChain is a decision by rita with a credential quinn stands
// behind by chain, quinn being an ordinary member by then.
func lesserIssuerChain(chain credentialChain) func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
	return func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
		t.Helper()
		ctx := context.Background()
		quinn := d.operator(t, "quinn")
		_, tok := mustCredential(t, d.authFixture, quinn.ID, nil)
		cred := chain(t, d, tok, rita)
		if _, err := d.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.root.ID, quinn.ID, store.RoleMember, nil); err != nil {
			t.Fatal(err)
		}
		_, _, err := d.srv.store.CastMemberDecision(store.WithDecidingCredential(ctx, cred, time.Now), id, rita.ID, row.approveOption(), "x")
		return err
	}
}

// issueOver makes a credential for principal id over REST with tok.
func (d *doorFixture) issueOver(t *testing.T, tok string, id int64) (int64, string) {
	t.Helper()
	rec := d.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", id), tok, `{"label":"issued"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("issue = %d %s", rec.Code, rec.Body)
	}
	got := decodeBody[schema.CreateCredentialResponseV1](t, rec)
	return got.Credential.ID, got.Token
}

// rotateOver rotates credential id over REST with tok and returns the
// replacement's id.
func (d *doorFixture) rotateOver(t *testing.T, tok string, id int64) int64 {
	t.Helper()
	rec := d.do(t, "POST", fmt.Sprintf("/v1/credentials/%d/rotate", id), tok, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("rotate = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.RotateCredentialResponseV1](t, rec).Credential.ID
}

// TestGatedApprovalSelfDecisionRefused is the behavioural test of §3.9,
// table-driven over every registered gate: the requester as decider gets
// ErrSelfDecision, a decider without the gate's permission gets
// ErrDecisionNeedsPermission, an act-as credential a lesser issuer stands
// behind, at any number of steps, gets ErrActAsDecision, so does one the
// requester made (issue #3162), and an owner succeeds (as requester too: an
// owner is exempt). A gate in the registry without a row here fails the test.
//
// Today the door only lets its agent request a gated action, and agents
// never decide, so the requester arm rewrites the stored requester to a
// human: the rule must hold for the human-requested kinds v2 adds.
func TestGatedApprovalSelfDecisionRefused(t *testing.T) {
	for _, table := range store.ApprovalGateTables() {
		if !slices.ContainsFunc(gateRows, func(r gateRow) bool { return r.table == table }) {
			t.Errorf("registered approval gate %s has no row in TestGatedApprovalSelfDecisionRefused", table)
		}
	}
	ctx := context.Background()
	type arm struct {
		name string
		run  func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error
		want error // nil: resolves
	}
	arms := []arm{
		{name: "the requester", want: store.ErrSelfDecision, run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
			d.setRequester(t, id, rita.ID)
			_, _, err := d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, rita.ID), id, rita.ID, row.approveOption(), "mine")
			return err
		}},
		{name: "a decider without the permission", want: store.ErrDecisionNeedsPermission, run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
			d.cutFromOperators(t, row.cut...)
			if held, err := d.srv.store.Permitted(ctx, rita.ID, row.perm); err != nil || held {
				t.Fatalf("rita holds %s = %v, %v after the cut; want not", row.perm, held, err)
			}
			_, _, err := d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, rita.ID), id, rita.ID, row.approveOption(), "x")
			return err
		}},
		{name: "a temporary room's owner without the permission", want: store.ErrDecisionNeedsPermission, run: func(t *testing.T, d *doorFixture, row gateRow, _ store.Principal, id int64) error {
			// The room's owner may decide in the approval channel, manages
			// the room, and holds nothing else (issue #3234).
			lobby, err := d.srv.store.CreateChannel(ctx, "lounge")
			if err != nil {
				t.Fatal(err)
			}
			openForRooms(t, d.authFixture, lobby)
			yes := true
			for _, ch := range []int64{lobby.ID, d.approvalCh.ID} {
				if _, err := d.srv.store.PutChannelMember(ctx, "system", ch, d.alice.ID, 0, &yes); err != nil {
					t.Fatal(err)
				}
			}
			room, err := d.srv.store.CreateTemporaryRoom(ctx, d.alice.ID, lobby.Name, true, schema.CreateTemporaryRoomRequestV1{}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if manages, err := d.srv.store.ManagesChannel(ctx, room.ID, d.alice.ID); err != nil || !manages {
				t.Fatalf("alice manages her room = %v, %v; want so", manages, err)
			}
			_, _, err = d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, d.alice.ID), id, d.alice.ID, row.approveOption(), "x")
			return err
		}},
		{name: "an act-as credential from a lesser issuer", want: store.ErrActAsDecision, run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
			quinn := d.operator(t, "quinn")
			cred, _, err := d.srv.store.CreateCredential(ctx, fmt.Sprintf("principal:%d", quinn.ID), rita.ID, "made by quinn", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.root.ID, quinn.ID, store.RoleMember, nil); err != nil {
				t.Fatal(err)
			}
			_, _, err = d.srv.store.CastMemberDecision(store.WithDecidingCredential(ctx, cred.ID, time.Now), id, rita.ID, row.approveOption(), "x")
			return err
		}},
		{name: "a lesser issuer's act-as credential, re-issued through itself", want: store.ErrActAsDecision, run: lesserIssuerChain(credentialChains["re-issued through itself"])},
		{name: "a lesser issuer's act-as credential, rotated through itself", want: store.ErrActAsDecision, run: lesserIssuerChain(credentialChains["rotated through itself"])},
		{name: "a lesser issuer's act-as credential, through a third operator's", want: store.ErrActAsDecision, run: lesserIssuerChain(credentialChains["through a third operator's"])},
		{name: "a lesser issuer's act-as credential, two steps in a row", want: store.ErrActAsDecision, run: lesserIssuerChain(credentialChains["two steps in a row"])},
		{name: "an act-as credential the requester made", want: store.ErrActAsDecision, run: requesterIssuedArm(func(t *testing.T, d *doorFixture) store.Principal { return d.operator(t, "quinn") })},
		{name: "an act-as credential the requester made, being an owner", run: requesterIssuedArm(func(_ *testing.T, d *doorFixture) store.Principal { return d.root })},
		{name: "an owner", run: func(t *testing.T, d *doorFixture, row gateRow, _ store.Principal, id int64) error {
			_, res, err := d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, d.root.ID), id, d.root.ID, row.approveOption(), "x")
			if err == nil && res == nil {
				t.Fatal("the owner's decision did not resolve")
			}
			return err
		}},
		{name: "an owner who is the requester", run: func(t *testing.T, d *doorFixture, row gateRow, _ store.Principal, id int64) error {
			d.setRequester(t, id, d.root.ID)
			_, res, err := d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, d.root.ID), id, d.root.ID, row.approveOption(), "x")
			if err == nil && res == nil {
				t.Fatal("the owner's decision did not resolve")
			}
			return err
		}},
	}
	sponsorAlone := arm{name: "the sponsor standing alone", want: store.ErrSelfDecision, run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
		sponsor := row.sponsor(t, d, id, rita)
		_, _, err := d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, sponsor.ID), id, sponsor.ID, row.approveOption(), "x")
		return err
	}}
	// The parties' arms (ADR-010 amendment item 4; security review of
	// #3151), for a gate whose parties include an agent's sponsor. sponsorOf
	// reads the request's sponsor without changing who requested it.
	// It seats the sponsor as a decider in the approval channel, so an
	// issuer check that asks only "could the issuer decide" would pass, and
	// the party rule is what refuses.
	sponsorOf := func(t *testing.T, d *doorFixture, id int64) store.Principal {
		t.Helper()
		r, err := d.srv.store.AgentScopeRequestByApproval(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		p, err := d.srv.store.PrincipalByID(ctx, r.SponsorID)
		if err != nil {
			t.Fatal(err)
		}
		yes := true
		if _, err := d.srv.store.PutChannelMember(ctx, "system", d.approvalCh.ID, p.ID, 0, &yes); err != nil {
			t.Fatal(err)
		}
		return p
	}
	partyArms := []arm{sponsorAlone}
	for _, name := range slices.Sorted(maps.Keys(credentialChains)) {
		partyArms = append(partyArms, arm{name: "a fully permitted decider with the sponsor's credential, " + name, want: store.ErrActAsDecision,
			run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
				sponsor := sponsorOf(t, d, id)
				_, tok := mustCredential(t, d.authFixture, sponsor.ID, nil)
				cred := credentialChains[name](t, d, tok, rita)
				_, _, err := d.srv.store.CastMemberDecision(store.WithDecidingCredential(ctx, cred, time.Now), id, rita.ID, row.approveOption(), "x")
				return err
			}})
	}
	partyArms = append(partyArms, []arm{
		{name: "a fully permitted decider with a credential the sponsor issued", want: store.ErrActAsDecision, run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
			// rita holds manage_members and may decide; only the credential
			// is wrong: its issuer is a party.
			sponsor := sponsorOf(t, d, id)
			cred, _, err := d.srv.store.CreateCredential(ctx, "system", rita.ID, "made by the sponsor", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.db.ExecContext(ctx, "UPDATE credentials SET issued_by = ? WHERE id = ?", sponsor.ID, cred.ID); err != nil {
				t.Fatal(err)
			}
			_, _, err = d.srv.store.CastMemberDecision(store.WithDecidingCredential(ctx, cred.ID, time.Now), id, rita.ID, row.approveOption(), "x")
			return err
		}},
		{name: "the issuer of the writer's act-as credential", want: store.ErrSelfDecision, run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
			// The request records rita as the issuer of the credential its
			// writer acted with: she is a party, with her own credential.
			if _, err := d.db.ExecContext(ctx, "UPDATE agent_scope_requests SET issuer_id = ? WHERE approval_id = ?", rita.ID, id); err != nil {
				t.Fatal(err)
			}
			_, _, err := d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, rita.ID), id, rita.ID, row.approveOption(), "x")
			return err
		}},
		{name: "a sign-in link credential the sponsor made", want: store.ErrActAsDecision, run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
			// The server makes sign-in links for members only, so the link
			// row is written here: rita's credential came from a link the
			// sponsor made, which makes the sponsor its issuer.
			sponsor := sponsorOf(t, d, id)
			cred, _, err := d.srv.store.CreateCredential(ctx, "system", rita.ID, "from a link", nil)
			if err != nil {
				t.Fatal(err)
			}
			now := d.srv.now().UnixMilli()
			if _, err := d.db.ExecContext(ctx, `INSERT INTO sign_in_links (code_hash, principal_id, created_by, created_at, expires_at, used_at, credential_id)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, "scope-test-link", rita.ID, sponsor.ID, now, now+60_000, now, cred.ID); err != nil {
				t.Fatal(err)
			}
			_, _, err = d.srv.store.CastMemberDecision(store.WithDecidingCredential(ctx, cred.ID, time.Now), id, rita.ID, row.approveOption(), "x")
			return err
		}},
		{name: "the sponsor standing alone, after losing a grant", want: store.ErrSelfDecision, run: func(t *testing.T, d *doorFixture, row gateRow, rita store.Principal, id int64) error {
			// The sponsor loses act_as_members between the request and the
			// decision but keeps manage_members: still a party, still
			// refused.
			sponsor := row.sponsor(t, d, id, rita)
			d.cutFromOperators(t, schema.PermActAsMembers)
			if held, err := d.srv.store.Permitted(ctx, sponsor.ID, schema.PermManageMembers); err != nil || !held {
				t.Fatalf("the sponsor holds manage_members = %v, %v; want held", held, err)
			}
			_, _, err := d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, sponsor.ID), id, sponsor.ID, row.approveOption(), "x")
			return err
		}},
	}...)
	for _, row := range gateRows {
		rowArms := arms
		if row.sponsor != nil {
			rowArms = append(slices.Clone(arms), partyArms...)
		}
		for _, a := range rowArms {
			t.Run(row.name+"/"+a.name, func(t *testing.T) {
				d := newDoorFixture(t, schema.PermManageMembers)
				rita := d.operator(t, "rita")
				yes := true
				if _, err := d.srv.store.PutChannelMember(ctx, "system", d.approvalCh.ID, rita.ID, 0, &yes); err != nil {
					t.Fatal(err)
				}
				id := row.raise(t, d)
				err := a.run(t, d, row, rita, id)
				if a.want == nil {
					if err != nil {
						t.Fatalf("err = %v, want resolved", err)
					}
					return
				}
				if !errors.Is(err, a.want) {
					t.Fatalf("err = %v, want %v", err, a.want)
				}
				if got, err := d.srv.store.ApprovalByID(ctx, id); err != nil || got.State != schema.ApprovalStatePending {
					t.Errorf("after the refusal, approval = %+v, %v; want pending", got, err)
				}
			})
		}
	}
}

// operator creates an operator named name.
func (d *doorFixture) operator(t *testing.T, name string) store.Principal {
	t.Helper()
	ctx := context.Background()
	p, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.root.ID, p.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	return p
}

// setRequester rewrites approval id's stored requester.
func (d *doorFixture) setRequester(t *testing.T, id, requester int64) {
	t.Helper()
	if _, err := d.db.ExecContext(context.Background(), "UPDATE approvals SET requester_id = ? WHERE id = ?", requester, id); err != nil {
		t.Fatal(err)
	}
}

// cutFromOperators takes perms from the operator role, as the owner.
func (d *doorFixture) cutFromOperators(t *testing.T, perms ...schema.Permission) {
	t.Helper()
	ctx := context.Background()
	doc, err := d.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision}
	for _, p := range perms {
		req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: p, Role: schema.PermissionRoleOperator, Granted: false})
	}
	if _, err := d.srv.store.PutPermissions(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.root.ID, req, time.Now()); err != nil {
		t.Fatalf("cut %v from operators: %v", perms, err)
	}
}

// TestGatedApprovalRegistryFullChain is the rule 3 chain for issue #2672:
// request -> notify -> resolve -> audit, with the decision permission found
// through the gate registry's admin_actions entry.
//
// The agent submits the account-recovery action list_recovery_requests, an
// approval is raised and notified. Operators keep manage_members (the
// agent's permission) but lose act_as_members (the action's decision
// permission, operatorPermission), so operator rita is refused: the registry
// resolved the gate to the catalog's decision permission. The requester arm
// is refused as a self-decision, and the requesting agent cannot decide at
// all. The owner resolves it, the agent runs it once, and the trail shows
// only the owner's counted decision. Then the second line: a table created
// on the live database after start links a second approval, and the owner's
// decision on it is refused and audited as approval_gate_unregistered.
func TestGatedApprovalRegistryFullChain(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermManageMembers)
	rita := d.operator(t, "rita")
	_, ritaTok := mustCredential(t, d.authFixture, rita.ID, nil)
	yes := true
	if _, err := d.srv.store.PutChannelMember(ctx, "system", d.approvalCh.ID, rita.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	d.cutFromOperators(t, schema.PermActAsMembers)
	if held, err := d.srv.store.Permitted(ctx, rita.ID, schema.PermManageMembers); err != nil || !held {
		t.Fatalf("rita holds manage_members = %v, %v; want held", held, err)
	}
	if result, err := d.srv.store.RecordRecoveryRequest(ctx, d.alice.Name, "192.0.2.8", d.srv.now()); err != nil || result != store.RecoveryRequestQueued {
		t.Fatalf("seed recovery request = %v, %v", result, err)
	}

	// Request and notify.
	id := d.submitGated(t, submitBody(schema.AdminActionListRecoveryRequests, nil, "", "check the queue"))
	d.waitNtfy(t, 1, "approval request")
	decide := fmt.Sprintf("/v1/approvals/%d/decisions", id)
	approve := `{"option_id":"run","reason":"ok"}`

	// rita holds the agent's manage_members but not the action's decision
	// permission act_as_members: refused.
	rec := d.do(t, "POST", decide, ritaTok, approve)
	assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if !strings.Contains(rec.Body.String(), "holds its permission") {
		t.Errorf("rita's refusal = %s; want the missing-permission refusal", rec.Body)
	}
	// The requester arm: with rita as the stored requester she is refused as
	// a self-decision, before her permission is read.
	d.setRequester(t, id, rita.ID)
	rec = d.do(t, "POST", decide, ritaTok, approve)
	assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if !strings.Contains(rec.Body.String(), "you requested this approval") {
		t.Errorf("rita's decision as requester = %s; want the self-decision refusal", rec.Body)
	}
	d.setRequester(t, id, d.agent.ID)
	// The requesting agent decides nothing.
	if rec := d.do(t, "POST", decide, d.agentTok, approve); rec.Code != http.StatusForbidden {
		t.Fatalf("the agent's decision = %d %s; want 403", rec.Code, rec.Body)
	}
	if a, err := d.srv.store.ApprovalByID(ctx, id); err != nil || a.State != schema.ApprovalStatePending {
		t.Fatalf("after the refused decisions, approval = %+v, %v; want pending", a, err)
	}

	// Resolve: the owner decides; quorum 1 resolves.
	d.decide(t, id, "run")
	d.waitNtfy(t, 2, "approval resolution")
	if rec := d.run(t, id, d.agentTok); rec.Code != http.StatusOK {
		t.Fatalf("run = %d %s", rec.Code, rec.Body)
	}

	// Audit: created -> the owner's counted decision -> resolved; the
	// refused attempts wrote no decision and no unregistered-gate row.
	var chain []string
	for _, e := range d.audit(t) {
		if e.Subject != fmt.Sprintf("approval:%d", id) {
			continue
		}
		switch e.Action {
		case store.AuditApprovalCreated, store.AuditDecisionCast, store.AuditApprovalResolved, store.AuditApprovalGateUnregistered:
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	want := []string{
		store.AuditApprovalCreated + " " + fmt.Sprintf("principal:%d", d.agent.ID),
		store.AuditDecisionCast + " " + fmt.Sprintf("principal:%d", d.root.ID),
		store.AuditApprovalResolved + " system",
	}
	if strings.Join(chain, "|") != strings.Join(want, "|") {
		t.Errorf("audit chain = %q, want %q", chain, want)
	}

	// The second line: a table created after start (the startup check never
	// saw it) links a second approval; the owner's decision is refused and
	// audited once, naming the table.
	second := d.submitGated(t, submitBody(schema.AdminActionListRecoveryRequests, nil, "", "again"))
	d.waitNtfy(t, 3, "second approval request")
	if _, err := d.db.ExecContext(ctx, `CREATE TABLE rogue_requests (id INTEGER PRIMARY KEY, request INTEGER REFERENCES approvals (id))`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.ExecContext(ctx, `INSERT INTO rogue_requests (request) VALUES (?)`, second); err != nil {
		t.Fatal(err)
	}
	assertErrorBody(t, d.do(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", second), d.rootTok, approve), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if a, err := d.srv.store.ApprovalByID(ctx, second); err != nil || a.State != schema.ApprovalStatePending {
		t.Fatalf("after the unregistered-gate refusal, approval = %+v, %v; want pending", a, err)
	}
	var rows []string
	for _, e := range d.audit(t) {
		if e.Action == store.AuditApprovalGateUnregistered {
			rows = append(rows, e.Actor+" "+e.Subject+" "+e.Detail)
		}
	}
	wantRows := []string{fmt.Sprintf("principal:%d approval:%d table=rogue_requests column=request", d.root.ID, second)}
	if !slices.Equal(rows, wantRows) {
		t.Errorf("%s rows = %q, want %q", store.AuditApprovalGateUnregistered, rows, wantRows)
	}
}
