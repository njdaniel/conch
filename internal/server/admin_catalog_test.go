package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestAdminCatalogMatchesRouteTable is the structural test of the catalog
// (ai-administrators §3.3, §5.3): it lists every action exactly once, each
// on a route that exists with the class and permission the catalog says, and
// none of the routes the design keeps out of it.
func TestAdminCatalogMatchesRouteTable(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	seen := map[schema.AdminAction]bool{}
	for _, e := range adminCatalog {
		if seen[e.action] {
			t.Errorf("%s is in the catalog twice", e.action)
		}
		seen[e.action] = true
		if !e.permission.AgentGrantable() {
			t.Errorf("%s needs %s, which no agent may hold", e.action, e.permission)
		}
		rt, ok := f.srv.routeByPattern[e.pattern]
		if !ok {
			t.Errorf("%s dispatches %q, which is not in the route table", e.action, e.pattern)
			continue
		}
		switch rt.access {
		case accessPermission:
			if rt.perm != e.operatorPermission() {
				t.Errorf("%s: route %q needs %s, the catalog says %s", e.action, e.pattern, rt.perm, e.permission)
			}
		case accessChannelManager:
			if e.permission != schema.PermManageChannels {
				t.Errorf("%s: a channel-manager route is the catalog's under manage_channels, not %s", e.action, e.permission)
			}
		case accessOperator, accessAuthenticated, accessOperatorOrSelf:
		default:
			t.Errorf("%s: route %q has class %d, which the door never dispatches", e.action, e.pattern, rt.access)
		}
		if strings.HasPrefix(e.pattern, "GET ") && e.gate != direct && e.action != schema.AdminActionListRecoveryRequests {
			t.Errorf("%s: only a recovery queue read is approval-gated", e.action)
		}
		if e.decisionPermission != "" && (e.gate != approval || e.permission != schema.PermManageMembers ||
			e.decisionPermission != schema.PermActAsMembers ||
			(e.action != schema.AdminActionListRecoveryRequests && e.action != schema.AdminActionIssueRecoveryResetLink)) {
			t.Errorf("%s: only the two approval-gated recovery actions have a separate decision permission", e.action)
		}
	}
	for _, a := range schema.AdminActions {
		if !seen[a] {
			t.Errorf("schema action %s has no catalog row", a)
		}
	}
	// What is never dispatched (§3.3), pinned by route.
	for _, p := range []string{
		"PUT /v1/principals/{id}/role",
		"PUT /v1/principals/{id}/sponsor",
		"PUT /v1/principals/{id}/manifest",
		"GET /v1/principals/{id}/manifest",
		"PUT /v1/principals/{id}/bot-profile",
		"GET /v1/principals/{id}/bot-profile",
		"POST /v1/principals/{id}/credentials",
		"POST /v1/credentials/{credential_id}/rotate",
		"POST /v1/credentials/{credential_id}/renew",
		"POST /v1/hooks",
		"POST /v1/principals/{id}/sign-in-links",
		"POST /v1/principals/hide",
		"POST /v1/channels/{channel}/nets",
		"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}",
		"GET /v1/guests",
		"POST /v1/guests/{id}/end",
		"POST /v1/approvals",
		"POST /v1/approvals/{id}/decisions",
		"POST /v1/admin/actions",
		"POST /v1/admin/actions/{approval_id}/run",
		"PUT /v1/permissions/setup",
	} {
		if _, ok := f.srv.routeByPattern[p]; !ok {
			t.Errorf("excluded route %q is no longer in the table: update the list", p)
		}
		if adminCatalogPatterns[p] {
			t.Errorf("excluded route %q is in the catalog", p)
		}
	}
	// The gated defaults the design names stay gated.
	for _, a := range []schema.AdminAction{
		schema.AdminActionDisableMember, schema.AdminActionEnableMember, schema.AdminActionHideMember,
		schema.AdminActionRevokeCredential, schema.AdminActionRevokeAllCredentials, schema.AdminActionRevokeHook,
		schema.AdminActionSetChannelVisibility, schema.AdminActionArchiveChannel, schema.AdminActionRemoveChannelMember,
		schema.AdminActionSetChannelMemberRights, schema.AdminActionDisableLinkJoiners, schema.AdminActionDisableInvitees,
		schema.AdminActionResumeInvites, schema.AdminActionSetJoinSettings, schema.AdminActionSetPermissions,
		schema.AdminActionBanChannelMember, schema.AdminActionUnbanChannelMember,
		schema.AdminActionRemoveMessage, schema.AdminActionListRecoveryRequests, schema.AdminActionIssueRecoveryResetLink,
	} {
		if adminCatalogByAction[a].gate != schema.AdminGateApproval {
			t.Errorf("%s must be gated by approval", a)
		}
	}
}

// TestAddChannelMemberBodyCarriesNoRights (security review of #1338): the
// dispatched body of add_channel_member names the member and nothing else.
func TestAddChannelMemberBodyCarriesNoRights(t *testing.T) {
	entry := adminCatalogByAction[schema.AdminActionAddChannelMember]
	ctx := context.WithValue(context.Background(), adminBuildingKey{}, entry)
	in := adminBuildInput{target: &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: 2, Name: "ops"}, params: json.RawMessage(`{"principal_id":7}`)}
	req, _, refusal := entry.build(ctx, nil, in)
	if refusal != nil {
		t.Fatal(refusal)
	}
	var body map[string]any
	if err := json.Unmarshal(req.body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body["id"] != float64(7) {
		t.Errorf("dispatched body = %s, want only the member", req.body)
	}
}

// TestDispatchMarkAdmitsOnlyItsRoute: every wrapper that admits the door's
// dispatch (humansOnlyBecause, the operator and permission classes,
// inviteCaller, the members gate) admits it on the route the mark names and
// no other: a request carrying the route mark of one catalog route answers,
// on any other route, what the same agent's undispatched request answers.
// The store's mark, the grant as authority, is set only with the route mark
// inside dispatch, whose request the mux must route to the catalog's own
// route (TestDispatchRoutesToItsCatalogRoute).
func TestDispatchMarkAdmitsOnlyItsRoute(t *testing.T) {
	d := newParityFixture(t)
	mark := adminCatalogByAction[schema.AdminActionListMembers]
	answer := func(rec *httptest.ResponseRecorder) string {
		var e schema.Error
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return fmt.Sprintf("%d %s", rec.Code, e.Code)
	}
	serve := func(method, path, body string, marked bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+d.agentTok)
		rec := httptest.NewRecorder()
		if !marked {
			d.srv.Handler().ServeHTTP(rec, req)
			return rec
		}
		// The agent's identity as the middleware would set it, plus the marks.
		_, cred, err := d.srv.store.ResolveRequestCredential(req.Context(), d.agentTok)
		if err != nil {
			t.Fatal(err)
		}
		ctx := withRequestCredential(withCredentialID(withCaller(req.Context(), d.agent), cred.ID), cred)
		ctx = context.WithValue(ctx, adminDispatchKey{}, adminDispatch{action: mark.action, pattern: mark.pattern, permission: mark.permission})
		d.srv.mux.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}
	checked := 0
	for _, rt := range d.srv.routes {
		// DELETE /v1/credentials/current ends the caller's own credential.
		if rt.pattern == mark.pattern || rt.access == accessExempt || isSocketRoute(rt.pattern) || rt.pattern == "DELETE /v1/credentials/current" {
			continue
		}
		method, path := fillPath(rt.pattern, &schema.AdminTargetV1{Kind: schema.AdminTargetPrincipal, ID: d.alice.ID, Name: "general"}, d.alice.ID)
		if strings.Contains(path, "{") {
			continue
		}
		body := ""
		if method == http.MethodPost || method == http.MethodPut {
			body = "{}"
		}
		want := answer(serve(method, path, body, false))
		got := answer(serve(method, path, body, true))
		if got != want && !strings.HasPrefix(want, "2") {
			t.Errorf("%s: marked for %s = %s, unmarked = %s", rt.pattern, mark.pattern, got, want)
		}
		if strings.HasPrefix(got, "2") && !strings.HasPrefix(want, "2") {
			t.Errorf("%s: a mark for another route admitted the agent (%s, unmarked %s)", rt.pattern, got, want)
		}
		checked++
	}
	if checked < 100 {
		t.Fatalf("checked %d routes", checked)
	}
	if p, _ := d.srv.store.PrincipalByID(context.Background(), d.alice.ID); p.DisabledAt != nil || p.HiddenAt != nil {
		t.Fatal("a mismatched mark acted on alice")
	}
}

// TestDispatchRoutesToItsCatalogRoute: every catalog row's built request is
// routed by the mux to that row's route, so the marks never reach another.
func TestDispatchRoutesToItsCatalogRoute(t *testing.T) {
	d := newParityFixture(t)
	for _, e := range adminCatalog {
		var target *schema.AdminTargetV1
		if e.target != "" {
			target = &schema.AdminTargetV1{Kind: e.target, ID: 7, Name: "general"}
		}
		method, path := fillPath(e.pattern, target, 7)
		req := httptest.NewRequest(method, path, nil)
		if _, pattern := d.srv.mux.Handler(req); pattern != e.pattern {
			t.Errorf("%s: %s %s routes to %q, not %q", e.action, method, path, pattern, e.pattern)
		}
	}
	// And dispatch refuses a request the mux would route elsewhere.
	wrong := adminCatalogByAction[schema.AdminActionListMembers]
	if _, err := d.srv.dispatch(context.Background(), wrong, 0, adminRequest{method: http.MethodPost, path: "/v1/principals/hide", body: []byte(`{}`)}); err == nil {
		t.Error("dispatch served a request the mux routes to another pattern")
	}
	_ = store.PrincipalAgent
}

// TestDispatchBindsTheChannelByID (security review of #1339): a member action
// names its channel by {channel} in the path, but the binding is the id. If a
// rename moves the name to another channel between the run's check and the
// dispatch, the route refuses target_changed instead of acting on the other.
func TestDispatchBindsTheChannelByID(t *testing.T) {
	ctx := context.Background()
	d := newParityFixture(t)
	entry := adminCatalogByAction[schema.AdminActionRemoveChannelMember]
	target := &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: d.side.ID}
	b, refusal := d.srv.buildAdminRequest(store.WithAdminDispatch(ctx), adminCaller{p: d.opal}, entry, target, json.RawMessage(fmt.Sprintf(`{"principal_id":%d}`, d.alice.ID)))
	if refusal != nil {
		t.Fatal(refusal)
	}
	if b.req.channelID != d.side.ID {
		t.Fatalf("built request binds channel %d, want %d", b.req.channelID, d.side.ID)
	}
	// side becomes side-old; general takes the name side.
	for _, r := range []struct{ id, from, to string }{
		{fmt.Sprint(d.side.ID), "side", "side-old"},
		{fmt.Sprint(d.general.ID), "general", "side"},
	} {
		if rec := d.do(t, "PUT", "/v1/channels/"+r.id+"/name", d.rootTok, fmt.Sprintf(`{"name":%q,"from":%q}`, r.to, r.from)); rec.Code != http.StatusOK {
			t.Fatalf("rename %s = %d %s", r.from, rec.Code, rec.Body)
		}
	}
	_, cred, err := d.srv.store.ResolveRequestCredential(ctx, d.opalTok)
	if err != nil {
		t.Fatal(err)
	}
	dctx := withRequestCredential(withCredentialID(withCaller(ctx, d.opal), cred.ID), cred)
	out, err := d.srv.dispatch(dctx, entry, 0, b.req)
	if err != nil {
		t.Fatal(err)
	}
	if out.status != http.StatusConflict || out.code != schema.ErrorCodeTargetChanged {
		t.Fatalf("dispatch after the rename = %d %s %s, want 409 target_changed", out.status, out.code, out.body)
	}
	if ok, err := d.srv.store.IsChannelMember(ctx, d.general.ID, d.alice.ID); err != nil || !ok {
		t.Errorf("alice in general (now named side) = %v, %v; the action reached the other channel", ok, err)
	}
}

// TestAdminParamsAreCanonical (security review of #1339): what is stored,
// shown and dispatched are the same canonical bytes, so a duplicate key
// cannot make the decider's card read otherwise than what runs.
func TestAdminParamsAreCanonical(t *testing.T) {
	ctx := context.Background()
	d := newParityFixture(t)
	for _, tc := range []struct {
		action schema.AdminAction
		target *schema.AdminTargetV1
		params string
		want   string
	}{
		{schema.AdminActionSetChannelVisibility, &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: d.side.ID}, `{"visibility":"private","visibility":"public"}`, `{"visibility":"public"}`},
		{schema.AdminActionSetPermissions, nil, `{"revision":2,"revision":3}`, `{"revision":3}`},
		{schema.AdminActionSetJoinSettings, nil, `{"joining_paused":false,"joining_paused":true}`, `{"joining_paused":true}`},
	} {
		b, refusal := d.srv.buildAdminRequest(store.WithAdminDispatch(ctx), adminCaller{p: d.opal}, adminCatalogByAction[tc.action], tc.target, json.RawMessage(tc.params))
		if refusal != nil {
			t.Fatalf("%s: %v", tc.action, refusal)
		}
		if string(b.params) != tc.want || string(b.req.body) != tc.want {
			t.Errorf("%s: stored %s, dispatched %s; want both %s", tc.action, b.params, b.req.body, tc.want)
		}
	}
}

// TestDirectActionsThatWidenReadAreClassified pins G10 (issue #2307,
// ai-administrators §3.3): the set of actions that run without a person's
// decision and widen who can read is exactly add_channel_member,
// export_audit and read_permission_audit, each accepted deliberately (the
// last reads export_audit's rows, narrowed, under the same permission, so it
// shows nothing export_audit does not; issue #3272). Every other direct
// action must be listed as not widening. A new direct action fails this test
// until it is classified, and a new widening one needs approval or Nick's
// decision.
func TestDirectActionsThatWidenReadAreClassified(t *testing.T) {
	widening := map[schema.AdminAction]bool{
		schema.AdminActionAddChannelMember: true,
		schema.AdminActionExportAudit:      true,
		// A subset of export_audit's rows under read_audit_log (#3272).
		schema.AdminActionReadPermissionAudit: true,
	}
	// widening only when the request says so, and then gated by approval:
	// a member link that names landing channels (security review of #2307).
	widensPerRequest := map[schema.AdminAction]string{
		schema.AdminActionCreateMemberLink: `{"kind":"member","landing_channels":["room"]}`,
	}
	notWidening := map[schema.AdminAction]bool{}
	for _, a := range []schema.AdminAction{
		schema.AdminActionListMembers, schema.AdminActionCreateMember, schema.AdminActionRenameMember,
		schema.AdminActionSetVoicePermission, schema.AdminActionSetInvitePermission,
		schema.AdminActionListCredentials, schema.AdminActionListHooks, schema.AdminActionListChannels,
		schema.AdminActionCreateChannel, schema.AdminActionRenameChannel, schema.AdminActionSetChannelDefault,
		schema.AdminActionRestoreChannel, schema.AdminActionListChannelMembers,
		schema.AdminActionListMemberLinks, schema.AdminActionCloseMemberLink, schema.AdminActionListLinkJoiners,
		schema.AdminActionPauseInvites, schema.AdminActionGetJoinSettings, schema.AdminActionGetPermissions,
		schema.AdminActionListReports, schema.AdminActionGetReport, schema.AdminActionUpdateReport,
		schema.AdminActionListChannelBans, schema.AdminActionSetChannelTopic,
	} {
		notWidening[a] = true
	}
	for _, e := range adminCatalog {
		if e.gate != schema.AdminGateDirect {
			if widening[e.action] || notWidening[e.action] {
				t.Errorf("%s is classified as direct but the catalog gates it", e.action)
			}
			continue
		}
		if body, ok := widensPerRequest[e.action]; ok {
			if e.gatedWhen == nil || e.gateFor(json.RawMessage(body)) != approval {
				t.Errorf("%s widens read access when it names channels, so that request must need approval", e.action)
			}
			if widening[e.action] || notWidening[e.action] {
				t.Errorf("%s is in two lists", e.action)
			}
			continue
		}
		switch {
		case widening[e.action] && notWidening[e.action]:
			t.Errorf("%s is in both lists", e.action)
		case !widening[e.action] && !notWidening[e.action]:
			t.Errorf("%s is a direct action nobody has classified. A direct action runs without a person's decision: if it widens who can read (adds a reader, exports data), it must be gated by approval, or its addition to the widening list here needs Nick's sign-off (G10, #2307); otherwise add it to the not-widening list", e.action)
		}
	}
	got := map[schema.AdminAction]bool{}
	for _, e := range adminCatalog {
		if e.gate == schema.AdminGateDirect && widening[e.action] {
			got[e.action] = true
		}
	}
	if len(got) != len(widening) {
		t.Errorf("the direct widening actions are %v, want exactly %v", got, widening)
	}
}

// TestBrakeActionsAreGatedPerRequest (issue #2307): applying a brake runs
// direct, lifting one needs approval, decided from the params; whatever does
// not clearly apply one is treated as a lift, and the catalog lists the
// stricter gate.
func TestBrakeActionsAreGatedPerRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action schema.AdminAction
		params string
		want   schema.AdminGate
	}{
		{"voice off", schema.AdminActionSetVoicePermission, `{"voice_allowed":false}`, direct},
		{"voice on", schema.AdminActionSetVoicePermission, `{"voice_allowed":true}`, approval},
		{"voice duplicate key lifts last", schema.AdminActionSetVoicePermission, `{"voice_allowed":false,"voice_allowed":true}`, approval},
		{"voice missing", schema.AdminActionSetVoicePermission, `{}`, approval},
		{"voice no params", schema.AdminActionSetVoicePermission, ``, approval},
		{"voice null", schema.AdminActionSetVoicePermission, `{"voice_allowed":null}`, approval},
		{"voice not an object", schema.AdminActionSetVoicePermission, `[false]`, approval},
		{"invite off", schema.AdminActionSetInvitePermission, `{"may_invite":false}`, direct},
		{"invite on", schema.AdminActionSetInvitePermission, `{"may_invite":true}`, approval},
		{"invite wrong field", schema.AdminActionSetInvitePermission, `{"voice_allowed":false}`, approval},
		{"voice later duplicate wins as in the route", schema.AdminActionSetVoicePermission, `{"Voice_Allowed":true,"voice_allowed":false}`, direct},
		{"voice later case variant lifts", schema.AdminActionSetVoicePermission, `{"voice_allowed":false,"VOICE_ALLOWED":true}`, approval},
		{"voice only a case variant is refused by the route, so gated", schema.AdminActionSetVoicePermission, `{"VOICE_ALLOWED":false}`, approval},
		{"voice unknown field", schema.AdminActionSetVoicePermission, `{"voice_allowed":false,"x":1}`, approval},
		{"invite later case variant lifts", schema.AdminActionSetInvitePermission, `{"may_invite":false,"May_Invite":true}`, approval},
		{"invite case variant off", schema.AdminActionSetInvitePermission, `{"MAY_INVITE":false}`, direct},
		{"invite trailing data", schema.AdminActionSetInvitePermission, `{"may_invite":false} {}`, approval},
		{"plain member link", schema.AdminActionCreateMemberLink, `{"kind":"member"}`, direct},
		{"member link no params", schema.AdminActionCreateMemberLink, ``, direct},
		{"member link with a landing channel", schema.AdminActionCreateMemberLink, `{"kind":"member","landing_channels":["private-room"]}`, approval},
		{"member link landing case variant", schema.AdminActionCreateMemberLink, `{"kind":"member","Landing_Channels":["x"]}`, approval},
		{"member link empty landing list", schema.AdminActionCreateMemberLink, `{"kind":"member","landing_channels":[]}`, direct},
		{"member link unreadable", schema.AdminActionCreateMemberLink, `[1]`, approval},
		{"disable stays gated", schema.AdminActionDisableMember, ``, approval},
		{"rename stays direct", schema.AdminActionRenameMember, `{"name":"x"}`, direct},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := adminCatalogByAction[tc.action]
			if got := e.gateFor(json.RawMessage(tc.params)); got != tc.want {
				t.Errorf("gateFor(%s) = %s, want %s", tc.params, got, tc.want)
			}
			agent := adminCaller{agent: true}
			if got := agent.gated(e, json.RawMessage(tc.params)); got != (tc.want == approval) {
				t.Errorf("agent gated = %v, want %v", got, tc.want == approval)
			}
			if human := (adminCaller{}); human.gated(e, json.RawMessage(tc.params)) {
				t.Error("a human at the door is never gated")
			}
		})
	}
	for _, a := range []schema.AdminAction{schema.AdminActionSetVoicePermission, schema.AdminActionSetInvitePermission} {
		if g := adminCatalogByAction[a].listedGate(); g != approval {
			t.Errorf("%s is listed as %s; the catalog shows the stricter gate", a, g)
		}
	}
}
