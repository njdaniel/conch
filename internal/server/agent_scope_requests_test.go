package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Agent scope re-approval over REST (Permissions V2 B5g, issue #3151).

// scopeChain is a door fixture with an operator, the sponsor, who made a
// public channel c and a private channel d, an agent it sponsors with no
// manifest, and rita, an operator who may decide in the approval channel,
// which is named the agent-scope approval channel.
type scopeChain struct {
	*doorFixture
	sponsor    store.Principal
	sponsorTok string
	rita       store.Principal
	ritaTok    string
	scout      store.Principal
	c, d       schema.ChannelV0
}

func newScopeChain(t *testing.T) *scopeChain {
	t.Helper()
	ctx := context.Background()
	f := &scopeChain{doorFixture: newDoorFixture(t)}
	f.sponsor, f.sponsorTok = newOperator(t, f.authFixture)
	f.rita = f.operator(t, "rita")
	_, f.ritaTok = mustCredential(t, f.authFixture, f.rita.ID, nil)
	yes := true
	if _, err := f.srv.store.PutChannelMember(ctx, "system", f.approvalCh.ID, f.rita.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	mk := func(name string, v schema.ChannelVisibility) schema.ChannelV0 {
		t.Helper()
		rec := f.do(t, "POST", "/v1/channels", f.sponsorTok, fmt.Sprintf(`{"name":%q,"visibility":%q}`, name, v))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", name, rec.Code, rec.Body)
		}
		return decodeBody[schema.CreateChannelResponse](t, rec).Channel
	}
	f.c, f.d = mk("c", schema.ChannelPublic), mk("d", schema.ChannelPrivate)
	var err error
	if f.scout, err = f.srv.store.CreateAgentSponsoredAs(ctx, "system", "scout", f.sponsor.ID); err != nil {
		t.Fatal(err)
	}
	f.nameScopeChannel(t, f.approvalCh.ID)
	return f
}

func (f *scopeChain) nameScopeChannel(t *testing.T, id int64) {
	t.Helper()
	rec := f.do(t, "PUT", "/v1/agents/settings", f.rootTok, fmt.Sprintf(`{"scope_request_channel_id":%d}`, id))
	if rec.Code != http.StatusOK {
		t.Fatalf("name the agent-scope channel = %d %s", rec.Code, rec.Body)
	}
}

func (f *scopeChain) manifest(channels ...schema.ChannelV0) schema.PutAgentManifestRequestV1 {
	req := schema.PutAgentManifestRequestV1{
		DisplayName: "scout", Tier: schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost},
	}
	for _, ch := range channels {
		req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: ch.ID,
			Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}})
	}
	return req
}

func (f *scopeChain) put(t *testing.T, tok string, req schema.PutAgentManifestRequestV1) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.scout.ID), tok, string(body))
}

// held writes req as the sponsor and wants it held: 202 with a pending
// request, and nothing written.
func (f *scopeChain) held(t *testing.T, req schema.PutAgentManifestRequestV1) schema.AgentScopeRequestV1 {
	t.Helper()
	before, beforeErr := f.srv.store.AgentManifestByPrincipal(context.Background(), f.scout.ID)
	rec := f.put(t, f.sponsorTok, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("the sponsor's widening = %d %s, want 202", rec.Code, rec.Body)
	}
	got := decodeBody[schema.PutAgentManifestResponseV1](t, rec)
	if got.ScopeRequest == nil || got.ScopeRequest.State != schema.AgentScopeRequestPending || got.ScopeRequest.Validate() != nil {
		t.Fatalf("202 body = %+v, want a pending request", got)
	}
	if got.ScopeRequest.AgentID != f.scout.ID || got.ScopeRequest.SponsorID != f.sponsor.ID || got.ScopeRequest.RequestedBy != f.sponsor.ID ||
		got.ScopeRequest.ChannelID != f.approvalCh.ID {
		t.Errorf("request = %+v", got.ScopeRequest)
	}
	after, afterErr := f.srv.store.AgentManifestByPrincipal(context.Background(), f.scout.ID)
	if (beforeErr == nil) != (afterErr == nil) || after.UpdatedAt != before.UpdatedAt {
		t.Errorf("the held write changed the manifest: %+v (%v) -> %+v (%v)", before, beforeErr, after, afterErr)
	}
	if got.Manifest.PrincipalID != f.scout.ID || (beforeErr == nil && len(got.Manifest.Channels) != len(before.Channels)) {
		t.Errorf("202 manifest = %+v, want the stored one", got.Manifest)
	}
	return *got.ScopeRequest
}

func (f *scopeChain) decideAs(t *testing.T, tok string, approval int64, option string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", approval), tok, fmt.Sprintf(`{"option_id":%q,"reason":"ok"}`, option))
}

func (f *scopeChain) apply(t *testing.T, tok string, request int64) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, "POST", fmt.Sprintf("/v1/agents/scope-requests/%d/apply", request), tok, "")
}

// TestAgentScopeRequestFullChain is the CLAUDE.md rule 3 chain for agent
// scope re-approval (issue #3151): the sponsor widens its agent's manifest,
// the write is held and answered 202 with the request, the approval is
// raised in the agent-scope approval channel and notified, rita (a holder of
// manage_members who is no party to it) approves, and the sponsor applies it
// once. Refused on the way: the sponsor deciding, rita's name on a decision
// made with a credential the sponsor made and re-issued through itself (issue
// #3415), the agent deciding, an apply before the approval, and a second
// apply. The trail reads request,
// the scope request, decision, resolution, and the apply.
func TestAgentScopeRequestFullChain(t *testing.T) {
	ctx := context.Background()
	f := newScopeChain(t)

	// Request: the sponsor's first manifest is a widening (D-B5-3 (b)).
	req := f.held(t, f.manifest(f.c))
	if _, err := f.srv.store.AgentManifestByPrincipal(ctx, f.scout.ID); err == nil {
		t.Fatal("the held first manifest was stored")
	}
	// Notify.
	f.waitNtfy(t, 1, "scope request")
	a, err := f.srv.store.ApprovalByID(ctx, req.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"scout"`, `"sponsor-op"`, "post in #c", "capability messages.post", "Neither the requester nor the sponsor"} {
		if !strings.Contains(a.Title+"\n"+a.Body, want) {
			t.Errorf("the approval card does not say %q:\n%s\n%s", want, a.Title, a.Body)
		}
	}

	// Refused: the sponsor (who is the requester) decides, though a
	// decider in the channel holding manage_members; the agent decides; an
	// apply before any decision.
	yes := true
	if _, err := f.srv.store.PutChannelMember(ctx, "system", f.approvalCh.ID, f.sponsor.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	rec := f.decideAs(t, f.sponsorTok, req.ApprovalID, store.AgentScopeApproveOption)
	assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	// The sponsor makes rita a credential and, with it, another in her name:
	// neither decides, and nothing can be applied.
	_, madeForRita := f.issueOver(t, f.sponsorTok, f.rita.ID)
	_, reissued := f.issueOver(t, madeForRita, f.rita.ID)
	for _, c := range []struct{ name, tok string }{{"re-issued through itself", reissued}, {"made by the sponsor", madeForRita}} {
		before := len(f.audit(t))
		rec := f.decideAs(t, c.tok, req.ApprovalID, store.AgentScopeApproveOption)
		assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
		if !strings.Contains(rec.Body.String(), "sign in yourself") {
			t.Errorf("%s: refusal = %s; want the act-as refusal", c.name, rec.Body)
		}
		// The refused decision is on record, as rita's, and is all that is.
		after := f.audit(t)[before:]
		if len(after) != 1 || after[0].Action != "access_denied" || after[0].Actor != auditPrincipal(f.rita.ID) ||
			after[0].Subject != "POST /v1/approvals/{id}/decisions" || after[0].Detail != schema.ErrorCodeDecisionNotPermitted {
			t.Errorf("%s: audit rows since = %+v; want one access_denied for rita's decision", c.name, after)
		}
	}
	_, scoutTok := mustCredential(t, f.authFixture, f.scout.ID, nil)
	if rec := f.decideAs(t, scoutTok, req.ApprovalID, store.AgentScopeApproveOption); rec.Code != http.StatusForbidden {
		t.Errorf("the agent's decision = %d %s, want 403", rec.Code, rec.Body)
	}
	assertErrorBody(t, f.apply(t, f.sponsorTok, req.ID), http.StatusConflict, schema.ErrorCodeApprovalNotApproved)
	// The agent cannot apply either: the route refuses agents.
	assertErrorBody(t, f.apply(t, scoutTok, req.ID), http.StatusForbidden, "forbidden")

	// Resolve: rita approves.
	if rec := f.decideAs(t, f.ritaTok, req.ApprovalID, store.AgentScopeApproveOption); rec.Code != http.StatusOK {
		t.Fatalf("rita's decision = %d %s", rec.Code, rec.Body)
	}
	f.waitNtfy(t, 2, "scope resolution")

	// Apply, once, from the stored row.
	rec = f.apply(t, f.sponsorTok, req.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d %s", rec.Code, rec.Body)
	}
	if got := decodeBody[schema.AgentScopeRequestV1](t, rec); got.State != schema.AgentScopeRequestApplied || got.AppliedAt == nil {
		t.Errorf("applied = %+v", got)
	}
	m, err := f.srv.store.AgentManifestByPrincipal(ctx, f.scout.ID)
	if err != nil || !m.AllowsChannel(f.c.ID, schema.ChannelPermissionPost) {
		t.Fatalf("manifest after the apply = %+v, %v", m, err)
	}
	assertErrorBody(t, f.apply(t, f.sponsorTok, req.ID), http.StatusConflict, schema.ErrorCodeApprovalAlreadyRun)
	assertErrorBody(t, f.apply(t, f.ritaTok, req.ID), http.StatusConflict, schema.ErrorCodeApprovalAlreadyRun)

	// The list: the sponsor sees its request, applied.
	rec = f.do(t, "GET", "/v1/agents/scope-requests", f.sponsorTok, "")
	if list := decodeBody[schema.AgentScopeRequestListV1](t, rec); rec.Code != http.StatusOK || !list.RequestsOn ||
		len(list.Requests) != 1 || list.Requests[0].State != schema.AgentScopeRequestApplied {
		t.Errorf("list = %d %+v", rec.Code, list)
	}

	// Audit: the chain on the approval, then the apply on the agent.
	var chain []string
	for _, e := range f.audit(t) {
		switch {
		case e.Subject == fmt.Sprintf("approval:%d", req.ApprovalID) &&
			(e.Action == store.AuditApprovalCreated || e.Action == schema.AuditActionAgentScopeRequested ||
				e.Action == store.AuditDecisionCast || e.Action == store.AuditApprovalResolved):
			chain = append(chain, e.Action+" "+e.Actor)
		case e.Subject == auditPrincipal(f.scout.ID) && (e.Action == schema.AuditActionAgentScopeApplied || e.Action == "manifest_created"):
			chain = append(chain, e.Action+" "+e.Actor+" "+e.Subject)
		}
	}
	sponsorA, scoutA := auditPrincipal(f.sponsor.ID), auditPrincipal(f.scout.ID)
	want := []string{
		store.AuditApprovalCreated + " " + sponsorA,
		schema.AuditActionAgentScopeRequested + " " + sponsorA,
		store.AuditDecisionCast + " " + auditPrincipal(f.rita.ID),
		store.AuditApprovalResolved + " system",
		"manifest_created " + sponsorA + " " + scoutA,
		schema.AuditActionAgentScopeApplied + " " + sponsorA + " " + scoutA,
	}
	if strings.Join(chain, "|") != strings.Join(want, "|") {
		t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
	}
}

// TestAgentScopeRequestVoiceChain is the CLAUDE.md rule 3 chain for a stored
// request that would give an agent voice (issue #3543), then for one that
// would not, for an agent an owner sponsors. Each goes from request to
// notification to rita's approval to the apply. The first is refused and
// voided over_ceiling, once, however often it is applied; the second is
// applied. v0.1.0-alpha.34 could hold the first: an owner's write on a
// credential an operator made, before voice was refused there (#3241). Here
// the write is held with ordinary grants, and the stored row is given voice.
func TestAgentScopeRequestVoiceChain(t *testing.T) {
	ctx := context.Background()
	f := newScopeChain(t)
	if _, err := f.srv.store.SetAgentSponsor(ctx, auditPrincipal(f.root.ID), f.root.ID, f.scout.ID, f.root.ID); err != nil {
		t.Fatal(err)
	}
	cred, rootTok := mustCredential(t, f.authFixture, f.root.ID, nil)
	if _, err := f.db.ExecContext(ctx, "UPDATE credentials SET issued_by = ? WHERE id = ?", f.sponsor.ID, cred.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.scout.ID, f.manifest(f.c)); err != nil {
		t.Fatal(err)
	}
	stored := func() schema.AgentManifestV1 {
		t.Helper()
		m, err := f.srv.store.AgentManifestByPrincipal(ctx, f.scout.ID)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	before := stored()
	withVoice := f.manifest(f.c, f.d)
	withVoice.Capabilities = append(withVoice.Capabilities, schema.CapabilityVoiceJoin)
	withVoice.Channels[0].Permissions = append(withVoice.Channels[0].Permissions, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk)

	rootA, ritaA, scoutA := auditPrincipal(f.root.ID), auditPrincipal(f.rita.ID), auditPrincipal(f.scout.ID)
	for i, tt := range []struct {
		name  string
		plant *schema.PutAgentManifestRequestV1
		// ends are the audit rows of the apply, after the approval's.
		ends []string
	}{
		{"with voice: voided", &withVoice, []string{schema.AuditActionAgentScopeVoided + " " + ritaA + " " + scoutA}},
		{"without voice: applied", nil, []string{
			"manifest_replaced " + rootA + " " + scoutA,
			schema.AuditActionAgentScopeApplied + " " + ritaA + " " + scoutA,
		}},
	} {
		since := len(f.audit(t))
		// Request.
		rec := f.put(t, rootTok, f.manifest(f.c, f.d))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("%s: write = %d %s, want 202", tt.name, rec.Code, rec.Body)
		}
		req := decodeBody[schema.PutAgentManifestResponseV1](t, rec).ScopeRequest
		if tt.plant != nil {
			raw, err := json.Marshal(tt.plant)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.ExecContext(ctx, "UPDATE agent_scope_requests SET manifest = ? WHERE id = ?", string(raw), req.ID); err != nil {
				t.Fatal(err)
			}
		}
		// Notify, resolve.
		f.waitNtfy(t, 2*i+1, tt.name+": request")
		if rec := f.decideAs(t, f.ritaTok, req.ApprovalID, store.AgentScopeApproveOption); rec.Code != http.StatusOK {
			t.Fatalf("%s: rita's decision = %d %s", tt.name, rec.Code, rec.Body)
		}
		f.waitNtfy(t, 2*i+2, tt.name+": resolution")

		// Apply, more than once: the answer is final.
		first := f.apply(t, f.ritaTok, req.ID)
		want := schema.AgentScopeRequestApplied
		if tt.plant != nil {
			want = schema.AgentScopeRequestVoided
			for _, rec := range []*httptest.ResponseRecorder{first, f.apply(t, f.ritaTok, req.ID), f.apply(t, f.rootTok, req.ID)} {
				assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeAgentScopeRequestStale)
				if msg := decodeBody[schema.Error](t, rec).Message; !strings.Contains(msg, "voided (over_ceiling): nothing was applied") {
					t.Errorf("%s: message %q does not say why", tt.name, msg)
				}
			}
			if after := stored(); !reflect.DeepEqual(after, before) {
				t.Errorf("%s: manifest %+v -> %+v, want unchanged", tt.name, before, after)
			}
		} else {
			if first.Code != http.StatusOK {
				t.Fatalf("%s: apply = %d %s", tt.name, first.Code, first.Body)
			}
			if after := stored(); !after.AllowsChannel(f.d.ID, schema.ChannelPermissionPost) {
				t.Errorf("%s: manifest = %+v, want the approved channel", tt.name, after)
			}
		}

		// The approver's list says what became of it.
		rec = f.do(t, "GET", "/v1/agents/scope-requests", f.ritaTok, "")
		if list := decodeBody[schema.AgentScopeRequestListV1](t, rec).Requests; len(list) != i+1 || list[0].ID != req.ID || list[0].State != want ||
			(list[0].VoidReason == schema.AgentScopeVoidOverCeiling) != (tt.plant != nil) {
			t.Errorf("%s: list = %+v, want the newest %s", tt.name, list, want)
		}

		// Audit: the approval's chain, then what the apply did, once.
		var chain []string
		for _, e := range f.audit(t)[since:] {
			switch {
			case e.Subject == fmt.Sprintf("approval:%d", req.ApprovalID) &&
				(e.Action == store.AuditApprovalCreated || e.Action == schema.AuditActionAgentScopeRequested ||
					e.Action == store.AuditDecisionCast || e.Action == store.AuditApprovalResolved):
				chain = append(chain, e.Action+" "+e.Actor)
			case e.Subject == scoutA && (strings.HasPrefix(e.Action, "agent_scope_") || strings.HasPrefix(e.Action, "manifest_")):
				chain = append(chain, e.Action+" "+e.Actor+" "+e.Subject)
			}
		}
		wantChain := append([]string{
			store.AuditApprovalCreated + " " + rootA,
			schema.AuditActionAgentScopeRequested + " " + rootA,
			store.AuditDecisionCast + " " + ritaA,
			store.AuditApprovalResolved + " system",
		}, tt.ends...)
		if !reflect.DeepEqual(chain, wantChain) {
			t.Errorf("%s: audit chain:\n got %q\nwant %q", tt.name, chain, wantChain)
		}
	}
}

// TestAgentScopeRequestRefusedChain: the same chain refused. Nothing is
// applied, the apply is refused, and the manifest is what it was.
func TestAgentScopeRequestRefusedChain(t *testing.T) {
	ctx := context.Background()
	f := newScopeChain(t)
	req := f.held(t, f.manifest(f.c, f.d))
	f.waitNtfy(t, 1, "scope request")
	if rec := f.decideAs(t, f.ritaTok, req.ApprovalID, store.AgentScopeRefuseOption); rec.Code != http.StatusOK {
		t.Fatalf("rita's refusal = %d %s", rec.Code, rec.Body)
	}
	f.waitNtfy(t, 2, "scope resolution")
	assertErrorBody(t, f.apply(t, f.sponsorTok, req.ID), http.StatusConflict, schema.ErrorCodeApprovalNotApproved)
	if _, err := f.srv.store.AgentManifestByPrincipal(ctx, f.scout.ID); err == nil {
		t.Error("a refused request was applied")
	}
	if got, err := f.srv.store.AgentScopeRequestByApproval(ctx, req.ApprovalID); err != nil || got.State != schema.AgentScopeRequestRefused {
		t.Errorf("request = %+v, %v; want refused", got, err)
	}
	if n := countAction(f.audit(t), schema.AuditActionAgentScopeApplied); n != 0 {
		t.Errorf("%d agent_scope_applied rows after a refusal", n)
	}
}

// TestAgentScopeRequestApplyVoided: an approved request whose base moved,
// or whose sponsor lost the ceiling, is voided at the apply, answered 409
// agent_scope_request_stale, and nothing it asked is written.
func TestAgentScopeRequestApplyVoided(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		between func(t *testing.T, f *scopeChain)
		reason  schema.AgentScopeVoidReason
	}{
		{"the manifest changed before the apply", func(t *testing.T, f *scopeChain) {
			// The owner writes directly, which applies (D-B5-3 (a)) and
			// voids the open request.
			if rec := f.put(t, f.rootTok, f.manifest(f.d)); rec.Code != http.StatusCreated {
				t.Fatalf("the owner's write = %d %s", rec.Code, rec.Body)
			}
		}, schema.AgentScopeVoidStale},
		{"the sponsor left c before the apply", func(t *testing.T, f *scopeChain) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, auditPrincipal(f.root.ID), f.c.ID, f.sponsor.ID, f.root.ID); err != nil {
				t.Fatal(err)
			}
		}, schema.AgentScopeVoidOverCeiling},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeChain(t)
			req := f.held(t, f.manifest(f.c))
			if rec := f.decideAs(t, f.ritaTok, req.ApprovalID, store.AgentScopeApproveOption); rec.Code != http.StatusOK {
				t.Fatalf("rita's decision = %d %s", rec.Code, rec.Body)
			}
			tt.between(t, f)
			assertErrorBody(t, f.apply(t, f.sponsorTok, req.ID), http.StatusConflict, schema.ErrorCodeAgentScopeRequestStale)
			got, err := f.srv.store.AgentScopeRequestByApproval(ctx, req.ApprovalID)
			if err != nil || got.State != schema.AgentScopeRequestVoided || got.VoidReason != tt.reason {
				t.Errorf("request = %+v, %v; want voided %s", got, err, tt.reason)
			}
			if m, err := f.srv.store.AgentManifestByPrincipal(ctx, f.scout.ID); err == nil && m.AllowsChannel(f.c.ID, schema.ChannelPermissionRead) {
				t.Error("the voided request's grant was written")
			}
		})
	}
}

// TestAgentScopeRequestsOff: with no agent-scope approval channel named, a
// held write is refused 409 agent_scope_requests_off and nothing is raised;
// a narrowing applies as before; an owner's widening applies directly.
func TestAgentScopeRequestsOff(t *testing.T) {
	ctx := context.Background()
	f := newScopeChain(t)
	if rec := f.put(t, f.rootTok, f.manifest(f.c, f.d)); rec.Code != http.StatusCreated {
		t.Fatalf("the owner's widening = %d %s", rec.Code, rec.Body)
	}
	f.nameScopeChannel(t, 0)
	// Above the ceiling is refused first, requests on or off.
	assertErrorBody(t, f.put(t, f.sponsorTok, f.manifest(f.c, f.d, schema.ChannelV0{ID: f.approvalCh.ID})), http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor)
	// A widening within the ceiling: refused requests-off.
	widen := f.manifest(f.c, f.d)
	widen.Capabilities = append(widen.Capabilities, schema.CapabilityApprovalsRequest)
	assertErrorBody(t, f.put(t, f.sponsorTok, widen), http.StatusConflict, schema.ErrorCodeAgentScopeRequestsOff)
	if open, err := f.srv.store.ListOpenApprovals(ctx); err != nil || len(open) != 0 {
		t.Errorf("open approvals = %+v, %v; want none", open, err)
	}
	if rec := f.put(t, f.sponsorTok, f.manifest(f.c)); rec.Code != http.StatusOK {
		t.Errorf("the sponsor's narrowing = %d %s, want 200", rec.Code, rec.Body)
	}
	rec := f.do(t, "GET", "/v1/agents/scope-requests", f.sponsorTok, "")
	if list := decodeBody[schema.AgentScopeRequestListV1](t, rec); list.RequestsOn || len(list.Requests) != 0 {
		t.Errorf("list = %+v, want off and empty", list)
	}
}

// TestAgentSettingsRoute: who reads and names the channel, and the #2307
// check on its deciders.
func TestAgentSettingsRoute(t *testing.T) {
	ctx := context.Background()
	f := newScopeChain(t)
	rec := f.do(t, "GET", "/v1/agents/settings", f.ritaTok, "")
	if got := decodeBody[schema.AgentSettingsV1](t, rec); rec.Code != http.StatusOK || got.ScopeRequestChannelID == nil || *got.ScopeRequestChannelID != f.approvalCh.ID {
		t.Errorf("settings = %d %+v", rec.Code, got)
	}
	// An operator does not hold change_server_settings.
	assertErrorBody(t, f.do(t, "PUT", "/v1/agents/settings", f.ritaTok, `{"scope_request_channel_id":0}`), http.StatusForbidden, schema.ErrorCodePermissionDenied)
	// A decider there without manage_members: refused, named.
	alice := f.alice
	yes := true
	if _, err := f.srv.store.PutChannelMember(ctx, "system", f.c.ID, alice.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	rec = f.do(t, "PUT", "/v1/agents/settings", f.rootTok, fmt.Sprintf(`{"scope_request_channel_id":%d}`, f.c.ID))
	assertErrorBody(t, rec, http.StatusConflict, "decider_lacks_manage_members")
	if !strings.Contains(rec.Body.String(), alice.Name) {
		t.Errorf("the refusal does not name %s: %s", alice.Name, rec.Body)
	}
	assertErrorBody(t, f.do(t, "PUT", "/v1/agents/settings", f.rootTok, `{}`), http.StatusBadRequest, "invalid_request")
	assertErrorBody(t, f.do(t, "PUT", "/v1/agents/settings", f.rootTok, `{"scope_request_channel_id":987654}`), http.StatusBadRequest, "invalid_request")
}
