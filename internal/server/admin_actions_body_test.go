package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestAdminDispatchedBodies (issue #1461): the four builders that dispatch a
// body now marshal the pkg/schema request type their route decodes, and the
// bytes are exactly what the anonymous structs sent before. A rights field in
// add_channel_member's params is still refused, and its body names only the
// member.
func TestAdminDispatchedBodies(t *testing.T) {
	channel := &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: 2, Name: "old"}
	tests := []struct {
		name    string
		action  schema.AdminAction
		target  *schema.AdminTargetV1
		params  string
		want    string
		refused bool
	}{
		{"create a member", schema.AdminActionCreateMember, nil, `{"name":"x"}`, `{"kind":"human","name":"x"}`, false},
		{"rename a channel", schema.AdminActionRenameChannel, channel, `{"name":"new"}`, `{"name":"new","from":"old"}`, false},
		{"add a member", schema.AdminActionAddChannelMember, channel, `{"principal_id":7}`, `{"id":7}`, false},
		{"add a member with rights", schema.AdminActionAddChannelMember, channel, `{"principal_id":7,"can_decide":true}`, "", true},
		// The refusal of a zero id is what keeps id,omitempty from sending {}.
		{"add member zero", schema.AdminActionAddChannelMember, channel, `{"principal_id":0}`, "", true},
		{"rights: decides", schema.AdminActionSetChannelMemberRights, channel, `{"principal_id":7,"can_decide":true}`, `{"can_decide":true}`, false},
		{"rights: manages", schema.AdminActionSetChannelMemberRights, channel, `{"principal_id":7,"manages":false}`, `{"manages":false}`, false},
		// The rows above are a human's at the door, gated by nothing, so
		// they confirm no operator join (issue #3160); an agent's are in
		// TestAdminDispatchedRightsConfirm.
		{"rights: both", schema.AdminActionSetChannelMemberRights, channel, `{"principal_id":7,"can_decide":false,"manages":true}`, `{"can_decide":false,"manages":true}`, false},
		// set_channel_topic (issue #1523): exactly {"topic":…}; "" clears it,
		// a missing topic is not a clear, and the topic is validated here.
		{"set a topic", schema.AdminActionSetChannelTopic, channel, `{"topic":"Incidents"}`, `{"topic":"Incidents"}`, false},
		{"clear the topic", schema.AdminActionSetChannelTopic, channel, `{"topic":""}`, `{"topic":""}`, false},
		{"topic missing", schema.AdminActionSetChannelTopic, channel, `{}`, "", true},
		{"topic null", schema.AdminActionSetChannelTopic, channel, `{"topic":null}`, "", true},
		{"topic with another field", schema.AdminActionSetChannelTopic, channel, `{"topic":"x","from":"y"}`, "", true},
		{"topic with a control character", schema.AdminActionSetChannelTopic, channel, `{"topic":"a\u0007b"}`, "", true},
		{"topic too long", schema.AdminActionSetChannelTopic, channel, `{"topic":"` + strings.Repeat("x", schema.MaxChannelTopicLength+1) + `"}`, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry, ok := adminCatalogByAction[tt.action]
			if !ok {
				t.Fatalf("no catalog entry for %s", tt.action)
			}
			ctx := context.WithValue(context.Background(), adminBuildingKey{}, entry)
			req, _, refusal := entry.build(ctx, nil, adminBuildInput{target: tt.target, params: json.RawMessage(tt.params)})
			if tt.refused {
				if refusal == nil {
					t.Fatalf("params %s were accepted, body %s", tt.params, req.body)
				}
				return
			}
			if refusal != nil {
				t.Fatalf("refused: %+v", refusal)
			}
			if string(req.body) != tt.want {
				t.Errorf("dispatched body = %s, want %s", req.body, tt.want)
			}
		})
	}
}

// TestAdminDispatchedRightsConfirm (issue #3160): set_channel_member_rights
// carries confirm_operator_standing exactly when this caller's submit raises
// an approval, which is then the confirmation: an agent's, never a human's.
func TestAdminDispatchedRightsConfirm(t *testing.T) {
	channel := &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: 2, Name: "old"}
	entry := adminCatalogByAction[schema.AdminActionSetChannelMemberRights]
	for _, tt := range []struct {
		name   string
		caller adminCaller
		want   string
	}{
		{"a human at the door", adminCaller{}, `{"manages":false}`},
		{"an agent, gated by the catalog", adminCaller{agent: true}, `{"manages":false,"confirm_operator_standing":true}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), adminBuildingKey{}, entry)
			req, _, refusal := entry.build(ctx, nil, adminBuildInput{caller: tt.caller, target: channel, params: json.RawMessage(`{"principal_id":7,"manages":false}`)})
			if refusal != nil {
				t.Fatalf("refused: %+v", refusal)
			}
			if string(req.body) != tt.want {
				t.Errorf("dispatched body = %s, want %s", req.body, tt.want)
			}
		})
	}
}

// TestAdminDoorOffersNoDryRun (issue #3250, Permissions V2 B7a): the door's
// requests for the three writes that take ?dry_run=1 carry no query, whatever
// the params say, so an AI administrator cannot dry-run through the door and
// set_permissions stays gated.
func TestAdminDoorOffersNoDryRun(t *testing.T) {
	person := &schema.AdminTargetV1{Kind: schema.AdminTargetPrincipal, ID: 7, Name: "alice"}
	tests := []struct {
		name   string
		action schema.AdminAction
		target *schema.AdminTargetV1
		params string
		path   string
	}{
		{"set_permissions", schema.AdminActionSetPermissions, nil, `{"revision":1,"changes":[{"permission":"use_camera","role":"member","granted":false}]}`, "/v1/permissions"},
		{"set_permissions, a profile", schema.AdminActionSetPermissions, nil, `{"revision":1,"profile":"private"}`, "/v1/permissions"},
		{"set_voice_permission", schema.AdminActionSetVoicePermission, person, `{"voice_allowed":false}`, "/v1/principals/7/voice-permission"},
		{"set_invite_permission", schema.AdminActionSetInvitePermission, person, `{"may_invite":false}`, "/v1/principals/7/invite-permission"},
		// A dry_run field is the body's, never the query: the route's
		// decoder refuses it as an unknown field.
		{"a dry_run param", schema.AdminActionSetVoicePermission, person, `{"voice_allowed":false,"dry_run":true}`, "/v1/principals/7/voice-permission"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry, ok := adminCatalogByAction[tt.action]
			if !ok {
				t.Fatalf("no catalog entry for %s", tt.action)
			}
			ctx := context.WithValue(context.Background(), adminBuildingKey{}, entry)
			req, _, refusal := entry.build(ctx, nil, adminBuildInput{target: tt.target, params: json.RawMessage(tt.params)})
			if refusal != nil {
				t.Fatalf("refused: %+v", refusal)
			}
			if req.query != "" || strings.Contains(req.path, "?") || req.path != tt.path {
				t.Errorf("dispatched %s %s?%s, want %s with no query", req.method, req.path, req.query, tt.path)
			}
		})
	}
}

// TestAdminDispatchedPermissionAuditQuery (issue #3272): read_permission_audit
// sends its params as the query of GET /v1/audit/permissions, and only
// category, before and limit; the values themselves are the route's to judge
// (TestAdminPermissionAuditDoor), so a bad one is sent as given.
func TestAdminDispatchedPermissionAuditQuery(t *testing.T) {
	tests := []struct {
		name    string
		params  string
		want    string
		refused bool
	}{
		{"no params", ``, "", false},
		{"empty object", `{}`, "", false},
		{"all three", `{"category":"agents","before":40,"limit":5}`, "before=40&category=agents&limit=5", false},
		{"a string limit", `{"limit":"5"}`, "limit=5", false},
		{"a bad category is the route's", `{"category":"nope"}`, "category=nope", false},
		{"a fractional limit is the route's", `{"limit":1.5}`, "limit=1.5", false},
		{"the export's cursor", `{"after":3}`, "", true},
		{"an unknown param", `{"category":"agents","dry_run":true}`, "", true},
		{"a null value", `{"limit":null}`, "", true},
		{"an object value", `{"category":{"x":1}}`, "", true},
		{"not an object", `["agents"]`, "", true},
	}
	entry, ok := adminCatalogByAction[schema.AdminActionReadPermissionAudit]
	if !ok {
		t.Fatal("no catalog entry for read_permission_audit")
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), adminBuildingKey{}, entry)
			req, _, refusal := entry.build(ctx, nil, adminBuildInput{params: json.RawMessage(tt.params)})
			if tt.refused {
				if refusal == nil {
					t.Fatalf("params %s were accepted, query %q", tt.params, req.query)
				}
				return
			}
			if refusal != nil {
				t.Fatalf("refused: %+v", refusal)
			}
			if req.method != "GET" || req.path != "/v1/audit/permissions" || req.query != tt.want || len(req.body) != 0 {
				t.Errorf("dispatched %s %s?%s body %q, want GET /v1/audit/permissions?%s and no body", req.method, req.path, req.query, req.body, tt.want)
			}
		})
	}
}
