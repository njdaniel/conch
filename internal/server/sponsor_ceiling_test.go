package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The agent grant ceiling at the server (Permissions V2 B5f, issue #3150):
// the 403 and 409 of a manifest write, the suspended list of the manifest
// answers, the at-use refusal audited sponsor_ceiling, and the full
// approval chain with the ceiling in play.

// seatOrdinary makes principalID a member of channelID by an ordinary path
// ("added", as an add by one of the channel's own managers records it), for
// a fixture whose channels have no ordinary manager to add with. The add is
// the store's; only the recorded provenance is set by hand.
func seatOrdinary(t *testing.T, srv *Server, channelID, principalID int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := srv.store.AddChannelMember(ctx, "system", channelID, principalID, 0); err != nil {
		t.Fatal(err)
	}
	path, ok := testDBPaths.Load(srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "UPDATE channel_members SET via = 'added' WHERE channel_id = ? AND principal_id = ?", channelID, principalID); err != nil {
		t.Fatal(err)
	}
}

// seatGeneral is seatOrdinary in f's "general".
func seatGeneral(t *testing.T, f *authFixture, principalID int64) {
	t.Helper()
	general, err := f.srv.store.ChannelByName(context.Background(), "general")
	if err != nil {
		t.Fatal(err)
	}
	seatOrdinary(t, f.srv, general.ID, principalID)
}

// ceilingChain is the fixture of the ceiling's approval chain: a door
// fixture (ntfy recorded) whose agent is sponsored by an operator, who made
// c (public) and d themselves, so they are ordinary members of both; the
// agent and root (a decider) are in both. The agent's manifest, written by
// its sponsor, grants read, post and the approval capabilities in c and d.
type ceilingChain struct {
	*doorFixture
	sponsor    store.Principal
	sponsorTok string
	c, d       schema.ChannelV0
}

func newCeilingChain(t *testing.T) *ceilingChain {
	t.Helper()
	ctx := context.Background()
	f := &ceilingChain{doorFixture: newDoorFixture(t)}
	f.sponsor, f.sponsorTok = newOperator(t, f.authFixture)
	mk := func(name string, v schema.ChannelVisibility) schema.ChannelV0 {
		t.Helper()
		rec := f.do(t, "POST", "/v1/channels", f.sponsorTok, fmt.Sprintf(`{"name":%q,"visibility":%q}`, name, v))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", name, rec.Code, rec.Body)
		}
		return decodeBody[schema.CreateChannelResponse](t, rec).Channel
	}
	f.c, f.d = mk("c", schema.ChannelPublic), mk("d", schema.ChannelPrivate)
	for _, ch := range []schema.ChannelV0{f.c, f.d} {
		for _, id := range []int64{f.agent.ID, f.root.ID} {
			if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/%s/members/%d", ch.Name, id), f.rootTok, ""); rec.Code >= 300 {
				t.Fatalf("add %d to %s = %d %s", id, ch.Name, rec.Code, rec.Body)
			}
		}
	}
	if rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/sponsor", f.agent.ID), f.rootTok,
		fmt.Sprintf(`{"sponsor_id":%d}`, f.sponsor.ID)); rec.Code != http.StatusOK {
		t.Fatalf("reassign = %d %s", rec.Code, rec.Body)
	}
	f.agentTok = newAgentToken(t, f.srv, f.agent.ID)
	// The owner replaces the door fixture's manifest with what the sponsor
	// may delegate, in the sponsor's own channels. The owner writes it: the
	// write widens, and since issue #3151 the sponsor's own widening is held
	// for approval (agent_scope_requests_test.go has that chain), while an
	// owner's applies directly, held to the sponsor's ceiling all the same.
	rec := f.putManifestAs(t, f.rootTok, f.chainManifest())
	if rec.Code != http.StatusOK {
		t.Fatalf("the owner's manifest = %d %s", rec.Code, rec.Body)
	}
	if got := decodeBody[schema.PutAgentManifestResponseV1](t, rec); len(got.Suspended) != 0 {
		t.Fatalf("suspended at the start: %+v", got.Suspended)
	}
	_ = ctx
	return f
}

func (f *ceilingChain) chainManifest() schema.PutAgentManifestRequestV1 {
	perms := []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}
	return schema.PutAgentManifestRequestV1{
		DisplayName: "helper", Tier: schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost,
			schema.CapabilityApprovalsRequest, schema.CapabilityApprovalsAwait, schema.CapabilityApprovalsCheck},
		Channels: []schema.ChannelGrant{{ChannelID: f.c.ID, Permissions: perms}, {ChannelID: f.d.ID, Permissions: perms}},
	}
}

func (f *ceilingChain) putManifestAs(t *testing.T, tok string, req schema.PutAgentManifestRequestV1) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.agent.ID), tok, string(body))
}

func (f *ceilingChain) suspendedAs(t *testing.T, tok string) []schema.SuspendedGrantV1 {
	t.Helper()
	rec := f.do(t, "GET", fmt.Sprintf("/v1/principals/%d/manifest", f.agent.ID), tok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET manifest = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.GetAgentManifestResponseV1](t, rec).Suspended
}

// TestSponsorCeilingAtUseFullChain is the CLAUDE.md rule 3 chain with the
// ceiling in play (issue #3150): the agent requests an approval in c over
// MCP, ntfy is notified, root decides it, the agent's await_decision
// returns, and the trail is asserted. Then the sponsor is removed from c
// between the gate's read and the agent's next request_approval there: the
// request is refused in its own transaction (sponsor_ceiling), nothing is
// stored, the suspension and the notice are present, and the agent's grant
// in d still works. A re-add on standing restores nothing; the sponsor
// joining c itself restores it, and the agent's next request goes through.
func TestSponsorCeilingAtUseFullChain(t *testing.T) {
	ctx := context.Background()
	f := newCeilingChain(t)

	// Request, notify, resolve.
	requested := mcpTool(t, f.srv, f.agentTok, "request_approval", approvalMCPArguments(f.c.ID, time.Now().Add(time.Hour)))
	if requested.code != "ok" {
		t.Fatalf("request_approval = %s %s", requested.code, requested.out)
	}
	var created schema.RequestApprovalOutput
	if err := json.Unmarshal(requested.out, &created); err != nil || created.ID == 0 {
		t.Fatalf("request_approval answered %s (%v)", requested.out, err)
	}
	f.waitNtfy(t, 1, "approval request")
	awaited := make(chan mcpToolResult, 1)
	go func() {
		awaited <- mcpTool(t, f.srv, f.agentTok, "await_decision", map[string]any{"approval_id": created.ID, "timeout_ms": 5000})
	}()
	f.decide(t, created.ID, "approve")
	f.waitNtfy(t, 2, "approval resolution")
	res := <-awaited
	var out schema.AwaitDecisionOutput
	if res.code != "ok" || json.Unmarshal(res.out, &out) != nil || out.State != schema.ApprovalStateResolved {
		t.Fatalf("await_decision = %s %s, want resolved", res.code, res.out)
	}

	// The sponsor is removed from c after the gate let the next request
	// through and before its write.
	removed := false
	f.srv.afterAgentGate = func(id int64) {
		if id != f.agent.ID || removed {
			return
		}
		removed = true
		if rec := f.do(t, "DELETE", fmt.Sprintf("/v1/channels/c/members/%d", f.sponsor.ID), f.rootTok, ""); rec.Code >= 300 {
			t.Errorf("remove the sponsor = %d %s", rec.Code, rec.Body)
		}
	}
	before, err := f.srv.store.ListOpenApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again := mcpTool(t, f.srv, f.agentTok, "request_approval", approvalMCPArguments(f.c.ID, time.Now().Add(time.Hour))); again.code != "forbidden" {
		t.Fatalf("request_approval after the sponsor's removal = %s %s, want forbidden", again.code, again.out)
	}
	f.srv.afterAgentGate = nil
	if !removed {
		t.Fatal("the gate hook never ran")
	}
	after, err := f.srv.store.ListOpenApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("approvals %d -> %d: the refused request stored one", len(before), len(after))
	}
	// The gate now refuses it too, audited the same.
	if again := mcpTool(t, f.srv, f.agentTok, "request_approval", approvalMCPArguments(f.c.ID, time.Now().Add(time.Hour))); again.code != "forbidden" {
		t.Fatalf("second request after the removal = %s, want forbidden", again.code)
	}
	// The grant in d works.
	if posted := mcpTool(t, f.srv, f.agentTok, "post_message", map[string]any{"channel": "d", "body": "still here"}); posted.code != "ok" {
		t.Fatalf("post in d = %s %s", posted.code, posted.out)
	}
	// The notice, to the owner and the sponsor.
	for _, who := range []store.Principal{f.root, f.sponsor} {
		notices, err := f.srv.store.ListAccountNotices(ctx, who.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(notices, func(n schema.AccountNoticeV1) bool {
			return n.Kind == schema.AccountNoticeKindAgentGrantsOverCeiling && n.AgentName == f.agent.Name
		}) {
			t.Errorf("%s has no agent_grants_over_ceiling notice: %+v", who.Name, notices)
		}
	}
	// The suspended list: to the owner and the sponsor, not to the agent.
	wantSuspended := []schema.SuspendedGrantV1{
		{ChannelID: f.c.ID, ChannelPermission: schema.ChannelPermissionRead, Reason: schema.SuspendedGrantSponsorNotMember},
		{ChannelID: f.c.ID, ChannelPermission: schema.ChannelPermissionPost, Reason: schema.SuspendedGrantSponsorNotMember},
	}
	for _, tok := range []string{f.rootTok, f.sponsorTok} {
		if got := f.suspendedAs(t, tok); !reflect.DeepEqual(got, wantSuspended) {
			t.Errorf("suspended = %+v, want %+v", got, wantSuspended)
		}
	}
	if got := f.suspendedAs(t, f.agentTok); got != nil {
		t.Errorf("the agent is shown its suspended grants: %+v", got)
	}

	// A re-add on standing restores nothing.
	if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/c/members/%d", f.sponsor.ID), f.rootTok, ""); rec.Code >= 300 {
		t.Fatalf("re-add = %d %s", rec.Code, rec.Body)
	}
	if got := f.suspendedAs(t, f.rootTok); len(got) != 2 {
		t.Errorf("after a standing re-add, suspended = %+v", got)
	}
	if rec := f.do(t, "DELETE", fmt.Sprintf("/v1/channels/c/members/%d", f.sponsor.ID), f.rootTok, ""); rec.Code >= 300 {
		t.Fatalf("remove again = %d %s", rec.Code, rec.Body)
	}
	// The sponsor joins c itself: restored.
	if rec := f.do(t, "POST", "/v1/channels/c/join", f.sponsorTok, ""); rec.Code >= 300 {
		t.Fatalf("join = %d %s", rec.Code, rec.Body)
	}
	if got := f.suspendedAs(t, f.rootTok); len(got) != 0 {
		t.Errorf("after the sponsor's own join, suspended = %+v", got)
	}
	third := mcpTool(t, f.srv, f.agentTok, "request_approval", approvalMCPArguments(f.c.ID, time.Now().Add(time.Hour)))
	if third.code != "ok" {
		t.Fatalf("request_approval after the restore = %s %s", third.code, third.out)
	}
	f.waitNtfy(t, 3, "the restored request")

	// The trail.
	agentA, rootA := auditPrincipal(f.agent.ID), auditPrincipal(f.root.ID)
	approval := fmt.Sprintf("approval:%d", created.ID)
	cSubject := fmt.Sprintf("channel:%d", f.c.ID)
	var chain []string
	started := false
	for _, e := range f.audit(t) {
		started = started || (e.Subject == approval && e.Action == store.AuditApprovalCreated)
		if !started {
			continue
		}
		switch {
		case e.Subject == approval:
			chain = append(chain, e.Action+" "+e.Actor)
		case e.Subject == cSubject && (e.Action == store.AuditMemberRemoved || e.Action == store.AuditMemberAdded) && strings.HasPrefix(e.Detail, fmt.Sprintf("principal=%d", f.sponsor.ID)):
			chain = append(chain, e.Action+" "+e.Actor)
		case e.Subject == agentA && (e.Action == schema.AuditActionAgentGrantSuspended || e.Action == schema.AuditActionAgentGrantRestored):
			chain = append(chain, e.Action+" "+strings.Fields(e.Detail)[0])
		case e.Action == "access_denied" && e.Actor == agentA && strings.Contains(e.Detail, "reason="+schema.AccessDeniedReasonSponsorCeiling):
			chain = append(chain, "access_denied sponsor_ceiling")
		case e.Action == store.AuditApprovalCreated && e.Actor == agentA:
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	cRead, cPost := fmt.Sprintf("grant=channel:%d/read", f.c.ID), fmt.Sprintf("grant=channel:%d/post", f.c.ID)
	sponsorA := auditPrincipal(f.sponsor.ID)
	want := []string{
		store.AuditApprovalCreated + " " + agentA,
		approvals.AuditNotifySent + " system",
		store.AuditDecisionCast + " " + rootA,
		store.AuditApprovalResolved + " system",
		approvals.AuditNotifySent + " system",
		store.AuditMemberRemoved + " " + rootA,
		schema.AuditActionAgentGrantSuspended + " " + cRead,
		schema.AuditActionAgentGrantSuspended + " " + cPost,
		"access_denied sponsor_ceiling",
		"access_denied sponsor_ceiling",
		store.AuditMemberAdded + " " + rootA,
		store.AuditMemberRemoved + " " + rootA,
		store.AuditMemberAdded + " " + sponsorA,
		schema.AuditActionAgentGrantRestored + " " + cRead,
		schema.AuditActionAgentGrantRestored + " " + cPost,
		store.AuditApprovalCreated + " " + agentA,
	}
	if strings.Join(chain, "|") != strings.Join(want, "|") {
		t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
	}
}

// TestManifestWriteCeiling is the at-write rule over REST: who may widen,
// and the 409 for an element above the ceiling, named, with no reason and
// nothing written.
func TestManifestWriteCeiling(t *testing.T) {
	for _, tt := range []struct {
		name string
		// write returns the writer's token and the request.
		write    func(t *testing.T, f *ceilingChain) (string, schema.PutAgentManifestRequestV1)
		code     int
		errCode  string
		contains string
	}{
		{"the sponsor narrows", func(_ *testing.T, f *ceilingChain) (string, schema.PutAgentManifestRequestV1) {
			req := f.chainManifest()
			req.Channels = req.Channels[1:]
			return f.sponsorTok, req
		}, http.StatusOK, "", ""},
		{"the sponsor grants a channel it is not in", func(t *testing.T, f *ceilingChain) (string, schema.PutAgentManifestRequestV1) {
			req := f.chainManifest()
			req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: f.approvalCh.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
			return f.sponsorTok, req
		}, http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor, "permission read"},
		{"the sponsor names no channel: answered alike", func(_ *testing.T, f *ceilingChain) (string, schema.PutAgentManifestRequestV1) {
			req := f.chainManifest()
			req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: 987654, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
			return f.sponsorTok, req
		}, http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor, "channel 987654"},
		{"the sponsor delegates admin.act", func(_ *testing.T, f *ceilingChain) (string, schema.PutAgentManifestRequestV1) {
			req := f.chainManifest()
			req.Capabilities = append(req.Capabilities, schema.CapabilityAdminAct)
			return f.sponsorTok, req
		}, http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor, "capability admin.act"},
		{"an owner, above the sponsor's ceiling", func(_ *testing.T, f *ceilingChain) (string, schema.PutAgentManifestRequestV1) {
			req := f.chainManifest()
			req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: f.approvalCh.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
			return f.rootTok, req
		}, http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor, ""},
		{"another operator widens: refused before the ceiling", func(t *testing.T, f *ceilingChain) (string, schema.PutAgentManifestRequestV1) {
			other, err := f.srv.store.CreatePrincipal(context.Background(), store.PrincipalHuman, "other-op")
			if err != nil {
				t.Fatal(err)
			}
			promote(t, f.authFixture, other)
			_, tok, err := f.srv.store.CreateCredential(context.Background(), "system", other.ID, "test", nil)
			if err != nil {
				t.Fatal(err)
			}
			req := f.chainManifest()
			req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: f.approvalCh.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
			return tok, req
		}, http.StatusForbidden, "forbidden", "only an owner or the agent's sponsor"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCeilingChain(t)
			was, err := f.srv.store.AgentManifestByPrincipal(context.Background(), f.agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			tok, req := tt.write(t, f)
			rec := f.putManifestAs(t, tok, req)
			if rec.Code != tt.code {
				t.Fatalf("PUT = %d %s, want %d", rec.Code, rec.Body, tt.code)
			}
			if tt.errCode == "" {
				return
			}
			assertErrorBody(t, rec, tt.code, tt.errCode)
			body := rec.Body.String()
			if !strings.Contains(body, tt.contains) {
				t.Errorf("body %s does not name %q", body, tt.contains)
			}
			for _, reason := range []string{"member", "standing", "lacks"} {
				if strings.Contains(body, reason) {
					t.Errorf("body %s gives a reason (%q)", body, reason)
				}
			}
			now, err := f.srv.store.AgentManifestByPrincipal(context.Background(), f.agent.ID)
			if err != nil || !reflect.DeepEqual(now, was) {
				t.Errorf("the refused write changed the manifest: %+v (%v)", now, err)
			}
		})
	}
}

// TestSponsorMoveClosesTheAgentsSockets: moving an agent to another sponsor
// ends every credential it had (issue #3416), so each socket opened with one
// closes at once with the revoked reason, on d, which the new sponsor is in,
// as on c, which they are not. The old token is a 401 and the answer says the
// agent holds no live credential. Given a new one, it is held to the new
// sponsor's ceiling (issue #3150): d opens and receives, c does not. Moving it
// to the sponsor it has changes nothing: the new token and socket stay.
func TestSponsorMoveClosesTheAgentsSockets(t *testing.T) {
	f := newCeilingChain(t)
	// A socket that closes was closed by the move, not by its re-check.
	f.srv.credRecheckInterval = time.Hour
	other, err := f.srv.store.CreatePrincipal(context.Background(), store.PrincipalHuman, "new-sponsor")
	if err != nil {
		t.Fatal(err)
	}
	promote(t, f.authFixture, other)
	// d is the old sponsor's; the new one is seated there by its manager,
	// an ordinary add.
	if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/d/members/%d", other.ID), f.sponsorTok, ""); rec.Code >= 300 {
		t.Fatalf("the manager adds the new sponsor to d = %d %s", rec.Code, rec.Body)
	}
	// The old sponsor's own credential and hook for the agent.
	rec := f.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", f.agent.ID), f.sponsorTok, `{"label":"by the sponsor"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("the sponsor issues a credential = %d %s", rec.Code, rec.Body)
	}
	bySponsor := decodeBody[schema.CreateCredentialResponseV1](t, rec).Token
	rec = f.do(t, "POST", "/v1/hooks", f.sponsorTok, fmt.Sprintf(`{"channel":"d","principal":%d}`, f.agent.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("the sponsor makes a hook = %d %s", rec.Code, rec.Body)
	}
	hook := "/v1/hooks/" + decodeBody[schema.CreateHookResponse](t, rec).Token
	ingest := func() int { return f.do(t, "POST", hook, "", `{"body":"from the hook"}`).Code }
	if code := ingest(); code >= 300 {
		t.Fatalf("before: the hook posts = %d", code)
	}

	base := wsTestServer(t, f.srv)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sockets := map[string]*frameLog{}
	for _, path := range []string{"/v1/ws?channel=c", "/v2/ws?channel=c", "/v1/ws?channel=d", "/v1/events/ws?channel=d"} {
		sockets[path+", the sponsor's token"] = recordFrames(dialAs(t, ctx, base, path, bySponsor))
		sockets[path+", the host's token"] = recordFrames(dialAs(t, ctx, base, path, f.agentTok))
	}

	move := func() schema.PrincipalAdminV1 {
		t.Helper()
		rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/sponsor", f.agent.ID), f.rootTok,
			fmt.Sprintf(`{"sponsor_id":%d}`, other.ID))
		if rec.Code != http.StatusOK {
			t.Fatalf("move the sponsor = %d %s", rec.Code, rec.Body)
		}
		return decodeBody[schema.PutAgentSponsorResponseV1](t, rec).Principal
	}
	if p := move(); p.LiveCredentials != 0 {
		t.Errorf("the answer counts %d live credentials after the move, want 0", p.LiveCredentials)
	}
	for name, sock := range sockets {
		closeErrContains(t, sock.closed(t, name), websocket.StatusPolicyViolation, reasonRevoked)
	}
	read := func(tok, channel string) int {
		return f.do(t, "GET", "/v1/channels/"+channel+"/messages", tok, "").Code
	}
	for name, tok := range map[string]string{"the sponsor's": bySponsor, "the host's": f.agentTok} {
		if code := read(tok, "d"); code != http.StatusUnauthorized {
			t.Errorf("after: %s token reads d = %d, want 401", name, code)
		}
	}
	if code := ingest(); code != http.StatusNotFound && code != http.StatusUnauthorized {
		t.Errorf("after: the old sponsor's hook posts = %d, want a refusal", code)
	}

	tok := newAgentToken(t, f.srv, f.agent.ID)
	if code := read(tok, "c"); code != http.StatusForbidden {
		t.Errorf("the new token reads c = %d, want 403: the new sponsor is not in it", code)
	}
	d := startReader(ctx, dialAs(t, ctx, base, "/v1/ws?channel=d", tok))
	if p := move(); p.LiveCredentials != 1 {
		t.Errorf("the same move again leaves %d live credentials, want 1", p.LiveCredentials)
	}
	rec = f.do(t, "POST", "/v1/channels/d/messages", f.rootTok, `{"body":"still here"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("post in d = %d %s", rec.Code, rec.Body)
	}
	d.waitForID(t, decodeBody[schema.PostMessageResponseV1](t, rec).Message.ID)
}

// TestSponsorMoveClosesASocketTheHostCutOff: a credential ended by another
// process (conchd on the host) leaves its sockets open until this server's
// next re-check, and a later move has no live credential to end for them. The
// route's own look at the new ceiling closes the one on c, which the new
// sponsor is not in, at once (issues #3150, #3416).
func TestSponsorMoveClosesASocketTheHostCutOff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f := newCeilingChain(t)
	f.srv.credRecheckInterval = time.Hour
	other, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "new-sponsor")
	if err != nil {
		t.Fatal(err)
	}
	promote(t, f.authFixture, other)
	sock := recordFrames(dialAs(t, ctx, wsTestServer(t, f.srv), "/v1/ws?channel=c", f.agentTok))
	if _, err := f.srv.store.RevokeAllCredentials(ctx, "system", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if !sock.open() {
		t.Fatal("setup: the host's revoke closed the socket itself")
	}
	if rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/sponsor", f.agent.ID), f.rootTok,
		fmt.Sprintf(`{"sponsor_id":%d}`, other.ID)); rec.Code != http.StatusOK {
		t.Fatalf("move the sponsor = %d %s", rec.Code, rec.Body)
	}
	closeErrContains(t, sock.closed(t, "the socket on c"), websocket.StatusPolicyViolation, "")
}
