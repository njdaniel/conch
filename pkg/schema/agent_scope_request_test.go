package schema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The wire shapes of agent scope re-approval (Permissions V2 B5g, issue
// #3151): all additive, so no published fixture changes and no version moves.

func TestAgentScopeRequestGoldenFixtures(t *testing.T) {
	for _, tt := range []struct {
		file string
		new  func() any
	}{
		{"agent-scope-request-v1.json", func() any { return new(AgentScopeRequestV1) }},
		{"agent-scope-request-v1-applied.json", func() any { return new(AgentScopeRequestV1) }},
		{"agent-scope-request-v1-voided.json", func() any { return new(AgentScopeRequestV1) }},
		{"agent-scope-request-list-v1.json", func() any { return new(AgentScopeRequestListV1) }},
		{"agent-scope-request-list-v1-empty.json", func() any { return new(AgentScopeRequestListV1) }},
		{"agent-settings-v1.json", func() any { return new(AgentSettingsV1) }},
		{"agent-settings-v1-none.json", func() any { return new(AgentSettingsV1) }},
		{"put-agent-settings-request-v1.json", func() any { return new(PutAgentSettingsRequestV1) }},
		{"put-agent-settings-request-v1-clear.json", func() any { return new(PutAgentSettingsRequestV1) }},
		// The 202 of a held write: the manifest as stored, and the request.
		{"put-agent-manifest-response-v1-held.json", func() any { return new(PutAgentManifestResponseV1) }},
		{"error-agent-scope-requests-off.json", func() any { return new(Error) }},
		{"error-agent-scope-request-stale.json", func() any { return new(Error) }},
		// A row for each new audit action, the applied one in both forms.
		// The detail of each is an example: detail is free text.
		{"audit-event-v1-agent-scope-requested.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-scope-applied.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-scope-applied-direct.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-scope-voided.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-scope-channel-set.json", func() any { return new(AuditEventV1) }},
	} {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

// The fixtures are valid documents carrying the values they exist to show.
func TestAgentScopeRequestFixturesValidate(t *testing.T) {
	for file, want := range map[string]AgentScopeRequestState{
		"agent-scope-request-v1.json":         AgentScopeRequestPending,
		"agent-scope-request-v1-applied.json": AgentScopeRequestApplied,
		"agent-scope-request-v1-voided.json":  AgentScopeRequestVoided,
	} {
		var r AgentScopeRequestV1
		readFixture(t, file, &r)
		if r.State != want {
			t.Errorf("%s: state %q, want %q", file, r.State, want)
		}
		if err := r.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v", file, err)
		}
	}
	var held PutAgentManifestResponseV1
	readFixture(t, "put-agent-manifest-response-v1-held.json", &held)
	if held.ScopeRequest == nil || held.Manifest.Validate() != nil || held.ScopeRequest.Validate() != nil {
		t.Errorf("held answer = %+v; want a valid manifest and request", held)
	}
	// A plain answer has no request: the field is additive.
	var plain PutAgentManifestResponseV1
	readFixture(t, "put-agent-manifest-response-v1.json", &plain)
	if plain.ScopeRequest != nil {
		t.Error("the published answer gained a scope request")
	}
	for file, code := range map[string]string{
		"error-agent-scope-requests-off.json":  ErrorCodeAgentScopeRequestsOff,
		"error-agent-scope-request-stale.json": ErrorCodeAgentScopeRequestStale,
	} {
		var e Error
		readFixture(t, file, &e)
		if e.Code != code {
			t.Errorf("%s: code %q, want %q", file, e.Code, code)
		}
	}
}

func TestAgentScopeRequestValidate(t *testing.T) {
	var good AgentScopeRequestV1
	readFixture(t, "agent-scope-request-v1.json", &good)
	for _, tt := range []struct {
		name   string
		change func(r *AgentScopeRequestV1)
		ok     bool
	}{
		{"as written", func(*AgentScopeRequestV1) {}, true},
		{"no id", func(r *AgentScopeRequestV1) { r.ID = 0 }, false},
		{"no channel", func(r *AgentScopeRequestV1) { r.ChannelID = 0 }, false},
		{"an unknown state", func(r *AgentScopeRequestV1) { r.State = "lost" }, false},
		{"voided without a reason", func(r *AgentScopeRequestV1) { r.State = AgentScopeRequestVoided }, false},
		{"a reason while pending", func(r *AgentScopeRequestV1) { r.VoidReason = AgentScopeVoidStale }, false},
		{"voided with an unknown reason", func(r *AgentScopeRequestV1) { r.State, r.VoidReason = AgentScopeRequestVoided, "gone" }, false},
		{"voided, over the ceiling", func(r *AgentScopeRequestV1) {
			r.State, r.VoidReason = AgentScopeRequestVoided, AgentScopeVoidOverCeiling
		}, true},
		{"an invalid manifest", func(r *AgentScopeRequestV1) { r.Manifest.Tier = "Z" }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := good
			tt.change(&r)
			if err := r.Validate(); (err == nil) != tt.ok {
				t.Errorf("Validate() = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

func TestPutAgentSettingsRequestValidate(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	for _, tt := range []struct {
		name string
		req  PutAgentSettingsRequestV1
		ok   bool
	}{
		{"a channel", PutAgentSettingsRequestV1{ScopeRequestChannelID: n(11)}, true},
		{"none", PutAgentSettingsRequestV1{ScopeRequestChannelID: n(0)}, true},
		{"missing", PutAgentSettingsRequestV1{}, false},
		{"negative", PutAgentSettingsRequestV1{ScopeRequestChannelID: n(-1)}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.req.Validate(); (err == nil) != tt.ok {
				t.Errorf("Validate() = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

// No request shape carries a secret, and the names are the design's.
func TestAgentScopeRequestNames(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(AgentScopeRequestV1{}), reflect.TypeOf(AgentScopeRequestListV1{}), reflect.TypeOf(AgentSettingsV1{})} {
		for i := range typ.NumField() {
			tag := typ.Field(i).Tag.Get("json")
			if strings.Contains(tag, "token") || strings.Contains(tag, "secret") || strings.Contains(tag, "credential") {
				t.Errorf("%s.%s has json tag %q: no scope request shape carries a secret", typ.Name(), typ.Field(i).Name, tag)
			}
		}
	}
	raw, err := json.Marshal(AgentScopeRequestListV1{Requests: []AgentScopeRequestV1{}})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"requests":[],"requests_on":false}` {
		t.Errorf("empty list = %s", raw)
	}
	for got, want := range map[string]string{
		ErrorCodeAgentScopeRequestsOff:     "agent_scope_requests_off",
		ErrorCodeAgentScopeRequestStale:    "agent_scope_request_stale",
		ErrorCodeAgentScopeRequestNotFound: "agent_scope_request_not_found",
		AuditActionAgentScopeRequested:     "agent_scope_requested",
		AuditActionAgentScopeApplied:       "agent_scope_applied",
		AuditActionAgentScopeVoided:        "agent_scope_voided",
		AuditActionAgentScopeChannelSet:    "agent_scope_channel_set",
	} {
		if got != want {
			t.Errorf("name %q, want %q", got, want)
		}
	}
}
