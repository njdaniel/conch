package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestParamKeyCollision (issue #3201): two different keys of one object that
// encoding/json would read as one struct field are found at any depth;
// exact duplicates, keys of different objects and bodies that are not JSON
// are not collisions.
func TestParamKeyCollision(t *testing.T) {
	deep := strings.Repeat(`{"a":`, 2000) + `{"k":1,"K":2}` + strings.Repeat(`}`, 2000)
	tests := []struct {
		name          string
		raw           string
		first, second string
		found         bool
	}{
		{"none", `{"limit":"channels_per_day","value":10}`, "", "", false},
		{"empty", ``, "", "", false},
		{"empty object", `{}`, "", "", false},
		{"scalar", `7`, "", "", false},
		{"case only, top level", `{"Value":0,"value":10}`, "Value", "value", true},
		{"case only, upper last", `{"value":10,"VALUE":0}`, "value", "VALUE", true},
		{"exact duplicate collapses, not a collision", `{"value":1,"value":2}`, "", "", false},
		{"exact duplicate then a case variant", `{"value":1,"value":2,"Value":3}`, "value", "Value", true},
		{"nested object", `{"revision":1,"x":{"a":1,"A":2}}`, "a", "A", true},
		{"array element", `{"revision":1,"limits":[{"limit":"channels_per_day","Value":0,"value":10}]}`, "Value", "value", true},
		{"second array element", `{"limits":[{"value":1},{"limit":"x","LIMIT":"y"}]}`, "limit", "LIMIT", true},
		{"top level array of objects", `[{"a":1,"A":2}]`, "a", "A", true},
		{"same key in sibling objects is fine", `{"limits":[{"value":1},{"Value":2}]}`, "", "", false},
		{"same key at different depths is fine", `{"value":1,"x":{"Value":2}}`, "", "", false},
		{"a value equal to a key is fine", `{"a":"A","b":["A","a"]}`, "", "", false},
		{"after a nested value", `{"x":{"y":[1,{"z":2}]},"X":3}`, "x", "X", true},
		{"Kelvin sign folds to k", "{\"kind\":\"member\",\"\u212aind\":\"agent\"}", "kind", "\u212aind", true},
		{"long s folds to s", "{\"state\":1,\"\u017ftate\":2}", "state", "\u017ftate", true},
		{"escaped key", `{"value":1,"\u0056alue":2}`, "value", "Value", true},
		{"not JSON reports none", `{"a":1,"A"`, "", "", false},
		{"trailing data reports none", `{"a":1} {"b":1,"B":2}`, "", "", false},
		{"deep nesting", deep, "k", "K", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, second, found := paramKeyCollision(json.RawMessage(tt.raw))
			if first != tt.first || second != tt.second || found != tt.found {
				t.Errorf("paramKeyCollision(%.80s) = %q, %q, %v; want %q, %q, %v", tt.raw, first, second, found, tt.first, tt.second, tt.found)
			}
		})
	}
}

// TestCanonicalJSONRefusesCaseCollisions (issue #3201): canonicalJSON, the
// bytes the decider is shown and the route runs, refuses keys equal under
// case folding at any depth; it still collapses exact duplicates, and a key
// written in another case alone is kept as written, so a body that differs
// only in key case reads differently to the decider.
func TestCanonicalJSONRefusesCaseCollisions(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		refused bool
	}{
		{"case only", `{"limit":"channels_per_day","Value":0,"value":10}`, "", true},
		{"nested", `{"revision":1,"changes":[{"permission":"use_voice","Granted":true,"granted":false}]}`, "", true},
		{"nested object", `{"a":{"b":1,"B":2}}`, "", true},
		{"exact duplicate", `{"revision":2,"revision":3}`, `{"revision":3}`, false},
		{"nested exact duplicate", `{"limits":[{"value":1,"value":2}]}`, `{"limits":[{"value":2}]}`, false},
		{"lower case", `{"value":10}`, `{"value":10}`, false},
		{"other case kept as written", `{"Value":10}`, `{"Value":10}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := canonicalJSON(json.RawMessage(tt.raw))
			if tt.refused {
				if err == nil {
					t.Fatalf("canonicalJSON(%s) = %s, want refused", tt.raw, got)
				}
				return
			}
			if err != nil || string(got) != tt.want {
				t.Errorf("canonicalJSON(%s) = %s, %v; want %s", tt.raw, got, err, tt.want)
			}
		})
	}
}

// TestAdminDoorRefusesCollidingKeys (issue #3201): a submit whose params hold
// two keys equal under case folding, at any depth and for any action, gated
// or direct, typed builder or passed body, answers 400 invalid_request,
// raises no approval, notifies nobody, changes nothing and is audited.
func TestAdminDoorRefusesCollidingKeys(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermManageMembers, schema.PermManageChannels, schema.PermChangeServerSettings)
	side, err := d.srv.store.CreateChannel(ctx, "side")
	if err != nil {
		t.Fatal(err)
	}
	chTarget := &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: side.ID}
	tests := []struct {
		name   string
		action schema.AdminAction
		target *schema.AdminTargetV1
		params string
	}{
		{"set_permissions limit value, top of an array element", schema.AdminActionSetPermissions, nil, `{"revision":1,"limits":[{"limit":"channels_per_day","Value":0,"value":10}]}`},
		{"set_permissions top level", schema.AdminActionSetPermissions, nil, `{"revision":1,"Revision":2,"limits":[{"limit":"channels_per_day","value":2}]}`},
		{"set_permissions change", schema.AdminActionSetPermissions, nil, `{"revision":1,"changes":[{"permission":"use_voice","role":"member","granted":false,"GRANTED":true}]}`},
		{"set_join_settings", schema.AdminActionSetJoinSettings, nil, `{"joining_paused":true,"Joining_Paused":false}`},
		{"set_voice_permission, direct when off", schema.AdminActionSetVoicePermission, principalTarget(d.alice.ID), `{"voice_allowed":false,"Voice_Allowed":false}`},
		{"create_member, a typed builder", schema.AdminActionCreateMember, nil, `{"name":"one","Name":"two"}`},
		{"set_channel_visibility, one field only", schema.AdminActionSetChannelVisibility, chTarget, `{"visibility":"private","Visibility":"public"}`},
		{"nested object", schema.AdminActionSetPermissions, nil, `{"revision":1,"x":{"a":1,"A":2}}`},
	}
	countApprovals := func() int {
		var n int
		if err := d.db.QueryRow("SELECT COUNT(*) FROM approvals").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	collisionAudits := func() int {
		n := 0
		for _, e := range d.audit(t) {
			if e.Action == "access_denied" && strings.Contains(e.Detail, "param_key_collision") {
				n++
			}
		}
		return n
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			approvalsBefore, auditsBefore := countApprovals(), collisionAudits()
			d.mu.Lock()
			notifiedBefore := len(d.notified)
			d.mu.Unlock()
			rec := d.do(t, http.MethodPost, "/v1/admin/actions", d.agentTok, submitBody(tt.action, tt.target, tt.params, "collide"))
			assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
			if !strings.Contains(rec.Body.String(), "differ only in case") {
				t.Errorf("refusal does not say why: %s", rec.Body)
			}
			if n := countApprovals(); n != approvalsBefore {
				t.Errorf("the refusal raised %d approvals", n-approvalsBefore)
			}
			if n := collisionAudits(); n != auditsBefore+1 {
				t.Errorf("param_key_collision audit rows = %d, want %d", n, auditsBefore+1)
			}
			d.mu.Lock()
			notified := len(d.notified)
			d.mu.Unlock()
			if notified != notifiedBefore {
				t.Errorf("the refusal notified %d times", notified-notifiedBefore)
			}
		})
	}
	if n, err := d.srv.store.ChannelsPerDay(ctx); err != nil || n != store.DefaultChannelsPerDay {
		t.Errorf("channels_per_day = %d (%v), want the default", n, err)
	}
	var made int
	if err := d.db.QueryRow("SELECT COUNT(*) FROM principals WHERE name IN ('one', 'two')").Scan(&made); err != nil || made != 0 {
		t.Errorf("create_member with colliding keys made %d members (%v)", made, err)
	}
}

// TestAdminCollidingKeysFullChain is the rule 3 chain for issue #3201. A
// normal set_permissions goes request, notify, resolve, run, audit as ever.
// The same request with a case variant of a key is refused at submit and
// never reaches a decision. And a stored body that somehow holds such keys
// (written past the door, into the approval's payload) is refused at run,
// audited as refused, and nothing changes: the run rebuilds from the stored
// body with the same check.
func TestAdminCollidingKeysFullChain(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermChangeServerSettings)
	revision := func() int64 {
		t.Helper()
		rec := d.do(t, http.MethodPost, "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionGetPermissions, nil, `{}`, ""))
		result := decodeBody[schema.AdminActionResultV1](t, rec)
		var doc schema.PermissionsResponseV1
		if rec.Code != http.StatusOK || result.Status != schema.AdminActionRan || json.Unmarshal(result.Result, &doc) != nil {
			t.Fatalf("get_permissions = %d %+v", rec.Code, result)
		}
		return doc.Revision
	}
	agentA, rootA := fmt.Sprintf("principal:%d", d.agent.ID), fmt.Sprintf("principal:%d", d.root.ID)
	chainOf := func(id int64, limitDetail string) []string {
		t.Helper()
		subject := fmt.Sprintf("approval:%d", id)
		var chain []string
		for _, e := range d.audit(t) {
			switch {
			case e.Subject == subject && (e.Action == store.AuditApprovalCreated || e.Action == store.AuditAdminActionRequested ||
				e.Action == "notify_sent" || e.Action == store.AuditDecisionCast || e.Action == store.AuditApprovalResolved ||
				e.Action == store.AuditAdminActionRan || e.Action == store.AuditAdminActionRefused):
				chain = append(chain, e.Action+" "+e.Actor)
			case e.Action == store.AuditPermissionsChanged && strings.Contains(e.Detail, limitDetail):
				chain = append(chain, e.Action+" "+e.Actor)
			}
		}
		return chain
	}

	// 1. The normal chain still passes.
	params := fmt.Sprintf(`{"revision":%d,"limits":[{"limit":"channels_per_day","value":2}]}`, revision())
	id := d.submitGated(t, submitBody(schema.AdminActionSetPermissions, nil, params, "fewer channels"))
	d.waitNtfy(t, 1, "approval request")
	d.decide(t, id, "run")
	d.waitNtfy(t, 2, "approval resolution")
	rec := d.run(t, id, d.agentTok)
	if res := decodeBody[schema.AdminActionResultV1](t, rec); rec.Code != http.StatusOK || res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusOK {
		t.Fatalf("run = %d %+v", rec.Code, res)
	}
	if n, err := d.srv.store.ChannelsPerDay(ctx); err != nil || n != 2 {
		t.Fatalf("channels_per_day = %d (%v) after the run, want 2", n, err)
	}
	want := []string{
		store.AuditApprovalCreated + " " + agentA,
		store.AuditAdminActionRequested + " " + agentA,
		"notify_sent system",
		store.AuditDecisionCast + " " + rootA,
		store.AuditApprovalResolved + " system",
		"notify_sent system",
		store.AuditPermissionsChanged + " " + agentA,
		store.AuditAdminActionRan + " " + agentA,
	}
	if got := chainOf(id, "limit.channels_per_day=default->2"); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("normal audit chain:\n got %q\nwant %q", got, want)
	}

	// 2. A crafted body never reaches a decision.
	var approvalsBefore int
	if err := d.db.QueryRow("SELECT COUNT(*) FROM approvals").Scan(&approvalsBefore); err != nil {
		t.Fatal(err)
	}
	crafted := fmt.Sprintf(`{"revision":%d,"limits":[{"limit":"channels_per_day","Value":0,"value":10}]}`, revision())
	rec = d.do(t, http.MethodPost, "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionSetPermissions, nil, crafted, "crafted"))
	assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
	var approvalsAfter int
	if err := d.db.QueryRow("SELECT COUNT(*) FROM approvals").Scan(&approvalsAfter); err != nil {
		t.Fatal(err)
	}
	if approvalsAfter != approvalsBefore {
		t.Errorf("the crafted body raised %d approvals", approvalsAfter-approvalsBefore)
	}
	refusedAtSubmit := false
	for _, e := range d.audit(t) {
		if e.Action == "access_denied" && e.Actor == agentA && strings.Contains(e.Detail, "invalid_request reason=param_key_collision") {
			refusedAtSubmit = true
		}
	}
	if !refusedAtSubmit {
		t.Error("the refusal at submit was not audited")
	}
	d.mu.Lock()
	notified := len(d.notified)
	d.mu.Unlock()
	if notified != 2 {
		t.Errorf("notified %d times, want 2 (the crafted body notified)", notified)
	}

	// 3. Defence in depth: a stored body holding colliding keys is refused at
	// run. The decider approved value 3; the stored body is then given a
	// case variant that, applied, would set 9.
	params = fmt.Sprintf(`{"revision":%d,"limits":[{"limit":"channels_per_day","value":3}]}`, revision())
	id = d.submitGated(t, submitBody(schema.AdminActionSetPermissions, nil, params, "three"))
	d.waitNtfy(t, 3, "second approval request")
	d.decide(t, id, "run")
	d.waitNtfy(t, 4, "second approval resolution")
	res, err := d.db.Exec("UPDATE approvals SET payload_json = replace(payload_json, ?, ?) WHERE id = ?",
		`{"limit":"channels_per_day","value":3}`, `{"limit":"channels_per_day","value":3,"Value":9}`, id)
	if err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := d.db.QueryRow("SELECT payload_json FROM approvals WHERE id = ?", id).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 || !strings.Contains(payload, `"Value":9`) {
		t.Fatalf("the stored body was not rewritten: %s", payload)
	}
	rec = d.run(t, id, d.agentTok)
	result := decodeBody[schema.AdminActionResultV1](t, rec)
	if rec.Code != http.StatusOK || result.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("run of the rewritten body = %d %+v, want the door's 400 as the result", rec.Code, result)
	}
	// The key check refused it, not canonicalJSON's shape check behind it.
	if !strings.Contains(string(result.Result), "differ only in case") {
		t.Fatalf("run of the rewritten body answered %s, want the key-collision refusal", result.Result)
	}
	if n, err := d.srv.store.ChannelsPerDay(ctx); err != nil || n != 2 {
		t.Errorf("channels_per_day = %d (%v) after the refused run, want 2 (unchanged)", n, err)
	}
	want = []string{
		store.AuditApprovalCreated + " " + agentA,
		store.AuditAdminActionRequested + " " + agentA,
		"notify_sent system",
		store.AuditDecisionCast + " " + rootA,
		store.AuditApprovalResolved + " system",
		"notify_sent system",
		store.AuditAdminActionRefused + " " + agentA,
	}
	if got := chainOf(id, "limit.channels_per_day=2->"); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("rewritten audit chain:\n got %q\nwant %q", got, want)
	}
}
