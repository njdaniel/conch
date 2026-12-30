package schema

import (
	"encoding/json"
	"strings"
	"testing"
)

// The wire shapes of the limits block (Permissions V2 B6, issue #3156): all
// additive, so no published fixture changes and no version moves.

func TestPermissionLimitsGoldenFixtures(t *testing.T) {
	for _, tt := range []struct {
		file string
		new  func() any
	}{
		// A lowered allowance, an untouched hourly bound and channels per
		// day stored as 0: none allowed.
		{"permissions-response-v1-limits.json", func() any { return new(PermissionsResponseV1) }},
		{"put-permissions-request-v1-limits.json", func() any { return new(PutPermissionsRequestV1) }},
		{"error-limit-above-ceiling.json", func() any { return new(Error) }},
		// The lifetime channel cap (#3157) on a server upgraded with
		// history: no cap, so no default, no effective bound and no ceiling.
		{"permissions-response-v1-channel-cap.json", func() any { return new(PermissionsResponseV1) }},
		{"error-channel-cap-reached.json", func() any { return new(Error) }},
		// The admin door's get_permissions output: the route's body,
		// verbatim, so it carries the block too.
		{"admin-action-result-v1-get-permissions-limits.json", func() any { return new(AdminActionResultV1) }},
	} {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

// The fixtures are valid documents carrying what they exist to show: a
// stored 0 survives as 0, distinct from an absent value. The fixtures of
// #3156 list the three limits of their day, in order; a server from before
// #3157 lists no channels_per_member.
func TestPermissionLimitsFixturesValidate(t *testing.T) {
	is := func(p *int64, n int64) bool { return p != nil && *p == n }
	checkBlock := func(t *testing.T, limits []PermissionLimitV1) {
		t.Helper()
		if len(limits) < 3 || len(limits) > len(PermissionLimits) {
			t.Fatalf("%d limits, want the three of #3156 at least, each once", len(limits))
		}
		for i, l := range limits {
			if l.Limit != PermissionLimits[i] {
				t.Errorf("limits[%d] = %s, want %s", i, l.Limit, PermissionLimits[i])
			}
		}
		if !is(limits[0].Value, 2) || !is(limits[0].Effective, 2) {
			t.Errorf("member_link_allowance = %+v, want stored 2, effective 2", limits[0])
		}
		if limits[1].Value != nil || limits[1].Effective == nil || limits[1].Default == nil || *limits[1].Effective != *limits[1].Default {
			t.Errorf("member_links_per_hour = %+v, want absent, effective the default", limits[1])
		}
		if !is(limits[2].Value, 0) || !is(limits[2].Effective, 0) {
			t.Errorf("channels_per_day = %+v, want stored 0 (none allowed), effective 0", limits[2])
		}
	}
	t.Run("permissions-response-v1-channel-cap.json", func(t *testing.T) {
		var r PermissionsResponseV1
		readFixture(t, "permissions-response-v1-channel-cap.json", &r)
		checkBlock(t, r.Limits)
		// A server from before the temporary-room limits (issue #3233).
		if len(r.Limits) != len(PermissionLimits)-len(TemporaryRoomLimits) {
			t.Fatalf("%d limits, want every limit but the temporary-room ones", len(r.Limits))
		}
		// No cap: absent, never 0.
		if c := r.Limits[3]; c.Limit != LimitChannelsPerMember || c.Value != nil || c.Default != nil || c.Effective != nil || c.Ceiling != nil {
			t.Errorf("channels_per_member = %+v, want no value, no default, no effective bound and no ceiling", c)
		}
	})
	t.Run("error-channel-cap-reached.json", func(t *testing.T) {
		var e Error
		readFixture(t, "error-channel-cap-reached.json", &e)
		if e.Code != ErrorCodeChannelCapReached || e.RetryAfterSeconds != 0 {
			t.Errorf("error = %+v, want %q with no retry: waiting does not cure it", e, ErrorCodeChannelCapReached)
		}
	})
	t.Run("permissions-response-v1-limits.json", func(t *testing.T) {
		var r PermissionsResponseV1
		readFixture(t, "permissions-response-v1-limits.json", &r)
		checkBlock(t, r.Limits)
	})
	t.Run("admin-action-result-v1-get-permissions-limits.json", func(t *testing.T) {
		var r AdminActionResultV1
		readFixture(t, "admin-action-result-v1-get-permissions-limits.json", &r)
		if err := r.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
		var body PermissionsResponseV1
		if err := json.Unmarshal(r.Result, &body); err != nil {
			t.Fatal(err)
		}
		checkBlock(t, body.Limits)
	})
	t.Run("put-permissions-request-v1-limits.json", func(t *testing.T) {
		var r PutPermissionsRequestV1
		readFixture(t, "put-permissions-request-v1-limits.json", &r)
		if err := r.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
		if len(r.Limits) != 3 || r.Limits[1].Value == nil || *r.Limits[1].Value != 0 || !r.Limits[2].Clear {
			t.Errorf("limits = %+v, want a set, a set to 0 and a clear", r.Limits)
		}
	})
	t.Run("error-limit-above-ceiling.json", func(t *testing.T) {
		var e Error
		readFixture(t, "error-limit-above-ceiling.json", &e)
		if e.Code != ErrorCodeLimitAboveCeiling {
			t.Errorf("code = %q, want %q", e.Code, ErrorCodeLimitAboveCeiling)
		}
	})
}

func TestPutPermissionsLimitsValidate(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	set := func(l PermissionLimit, v int64) PermissionLimitChangeV1 {
		return PermissionLimitChangeV1{Limit: l, Value: n(v)}
	}
	clearOf := func(l PermissionLimit) PermissionLimitChangeV1 {
		return PermissionLimitChangeV1{Limit: l, Clear: true}
	}
	req := func(cs ...PermissionLimitChangeV1) PutPermissionsRequestV1 {
		return PutPermissionsRequestV1{Revision: 2, Limits: cs}
	}
	many := make([]PermissionLimitChangeV1, MaxPermissionLimitChanges+1)
	for i := range many {
		many[i] = set(LimitChannelsPerDay, 1)
	}
	for _, tt := range []struct {
		name    string
		req     PutPermissionsRequestV1
		wantErr string
	}{
		{"set one", req(set(LimitMemberLinkAllowance, 3)), ""},
		{"set to 0, none allowed", req(set(LimitChannelsPerDay, 0)), ""},
		{"set to the most", req(set(LimitMemberLinksPerHour, MaxPermissionLimitValue)), ""},
		{"clear one", req(clearOf(LimitMemberLinksPerHour)), ""},
		{"set and clear", req(set(LimitMemberLinkAllowance, 1), clearOf(LimitChannelsPerDay)), ""},

		{"limits with changes", PutPermissionsRequestV1{Revision: 1, Limits: []PermissionLimitChangeV1{clearOf(LimitChannelsPerDay)},
			Changes: []PermissionChangeV1{{Permission: PermUseVoice, Role: PermissionRoleMember}}}, "exactly one of changes, preset, limits and profile"},
		{"limits with a preset", PutPermissionsRequestV1{Revision: 1, Limits: []PermissionLimitChangeV1{clearOf(LimitChannelsPerDay)},
			Preset: PresetGroup}, "exactly one of changes, preset, limits and profile"},
		{"empty limits", PutPermissionsRequestV1{Revision: 2, Limits: []PermissionLimitChangeV1{}}, "limits must have 1 to 16 entries"},
		{"too many limits", req(many...), "limits must have 1 to 16 entries"},
		{"no revision", PutPermissionsRequestV1{Limits: []PermissionLimitChangeV1{clearOf(LimitChannelsPerDay)}}, "revision must be positive"},
		{"set the lifetime channel cap", req(set(LimitChannelsPerMember, 25)), ""},
		{"clear the lifetime channel cap", req(clearOf(LimitChannelsPerMember)), ""},
		{"unknown limit", req(set("rooms_at_once", 1)), "limits[0].limit must be one of: member_link_allowance, member_links_per_hour, channels_per_day, channels_per_member, temporary_rooms_owned_per_person, temporary_room_creations_per_hour, temporary_rooms_at_once, temporary_room_max_capacity"},
		{"empty limit", req(clearOf("")), "limits[0].limit must be one of"},
		{"twice", req(set(LimitChannelsPerDay, 1), clearOf(LimitChannelsPerDay)), "limits[1] sets channels_per_day a second time"},
		{"neither value nor clear", req(PermissionLimitChangeV1{Limit: LimitChannelsPerDay}), "limits[0] must give exactly one of value and clear"},
		{"both value and clear", req(PermissionLimitChangeV1{Limit: LimitChannelsPerDay, Value: n(1), Clear: true}), "limits[0] must give exactly one of value and clear"},
		{"negative", req(set(LimitChannelsPerDay, -1)), "limits[0].value must be from 0 to 1000000"},
		{"past the most", req(set(LimitChannelsPerDay, MaxPermissionLimitValue+1)), "limits[0].value must be from 0 to 1000000"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.req.Validate(), tt.wantErr)
		})
	}
}

// The block is optional both ways: an answer or a request without it is
// byte-for-byte what it was (every published fixture included), a document
// from before B6 reads no limits, a stored 0 is kept apart from an absent
// value, and a later limit is kept by name.
func TestPermissionLimitsOptional(t *testing.T) {
	for _, v := range []any{PermissionsResponseV1{Revision: 1}, PutPermissionsRequestV1{Revision: 1, Preset: PresetGroup}} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "limits") {
			t.Errorf("Marshal = %s, want limits omitted when unset", raw)
		}
	}
	var before PermissionsResponseV1
	readFixture(t, "permissions-response-v1.json", &before)
	if before.Limits != nil {
		t.Errorf("a document from before B6 reads limits %+v, want none", before.Limits)
	}
	var zero, absent PermissionLimitV1
	if err := json.Unmarshal([]byte(`{"limit":"channels_per_day","value":0,"default":10,"effective":0}`), &zero); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"limit":"channels_per_day","default":10,"effective":10}`), &absent); err != nil {
		t.Fatal(err)
	}
	if zero.Value == nil || *zero.Value != 0 || absent.Value != nil {
		t.Errorf("value 0 = %v, absent = %v; want 0 kept apart from absent", zero.Value, absent.Value)
	}
	raw, err := json.Marshal(zero)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"value":0`) {
		t.Errorf("Marshal = %s, want a stored 0 sent", raw)
	}
	var later PermissionLimitV1
	if err := json.Unmarshal([]byte(`{"limit":"a_later_limit","default":1,"effective":1}`), &later); err != nil {
		t.Fatal(err)
	}
	if later.Limit != "a_later_limit" || later.Limit.Valid() {
		t.Errorf("limit = %q, want the unknown value kept by name", later.Limit)
	}
	if TSVocabularyModes["PermissionLimit"] != TSTolerant {
		t.Error("PermissionLimit is strict; its contract says a client shows a limit it does not know by its name")
	}
	if ErrorCodeLimitAboveCeiling != "limit_above_ceiling" {
		t.Errorf("ErrorCodeLimitAboveCeiling = %q", ErrorCodeLimitAboveCeiling)
	}
	if ErrorCodeChannelCapReached != "channel_cap_reached" {
		t.Errorf("ErrorCodeChannelCapReached = %q", ErrorCodeChannelCapReached)
	}
}

// An unbounded limit (channels_per_member on a server upgraded with
// history, #3157) is sent with no default and no effective bound: absent is
// "no bound", and 0, none allowed, survives as 0.
func TestPermissionLimitUnbounded(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	for _, tt := range []struct {
		name string
		v    PermissionLimitV1
		want string
	}{
		{"no cap", PermissionLimitV1{Limit: LimitChannelsPerMember}, `{"limit":"channels_per_member"}`},
		{"the default of a new server", PermissionLimitV1{Limit: LimitChannelsPerMember, Default: n(10), Effective: n(10)},
			`{"limit":"channels_per_member","default":10,"effective":10}`},
		{"none allowed", PermissionLimitV1{Limit: LimitChannelsPerMember, Value: n(0), Effective: n(0)},
			`{"limit":"channels_per_member","value":0,"effective":0}`},
		{"no cap under a ceiling", PermissionLimitV1{Limit: LimitChannelsPerMember, Effective: n(5), Ceiling: n(5)},
			`{"limit":"channels_per_member","effective":5,"ceiling":5}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(tt.v)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tt.want {
				t.Errorf("Marshal = %s, want %s", raw, tt.want)
			}
			var back PermissionLimitV1
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatal(err)
			}
			again, _ := json.Marshal(back)
			if string(again) != tt.want {
				t.Errorf("round trip = %s, want %s", again, tt.want)
			}
		})
	}
}
