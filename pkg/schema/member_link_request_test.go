package schema

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// The member link request shapes (issue #2949) and the additive fields B2b
// puts on InviteV2 and the joining settings.
func TestMemberLinkRequestGoldenFixtures(t *testing.T) {
	tests := []struct {
		file string
		new  func() any
	}{
		{"create-member-link-request-request-v1.json", func() any { return new(CreateMemberLinkRequestRequestV1) }},
		{"create-member-link-request-request-v1-empty.json", func() any { return new(CreateMemberLinkRequestRequestV1) }},
		{"member-link-request-v1.json", func() any { return new(MemberLinkRequestV1) }},
		{"member-link-request-v1-braked.json", func() any { return new(MemberLinkRequestV1) }},
		{"member-link-request-v1-approved.json", func() any { return new(MemberLinkRequestV1) }},
		{"member-link-request-v1-claimed.json", func() any { return new(MemberLinkRequestV1) }},
		{"member-link-request-list-v1.json", func() any { return new(MemberLinkRequestListV1) }},
		{"member-link-request-list-v1-empty.json", func() any { return new(MemberLinkRequestListV1) }},
		{"claim-member-link-request-response-v1.json", func() any { return new(ClaimMemberLinkRequestResponseV1) }},
		{"invite-v2-requested.json", func() any { return new(InviteV2) }},
		{"join-settings-v1-link-requests.json", func() any { return new(JoinSettingsV1) }},
		{"put-join-settings-request-v1-link-requests.json", func() any { return new(PutJoinSettingsRequestV1) }},
		{"put-join-settings-request-v1-link-requests-off.json", func() any { return new(PutJoinSettingsRequestV1) }},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
	t.Run("fixtures validate", func(t *testing.T) {
		var req CreateMemberLinkRequestRequestV1
		decodeFixture(t, "create-member-link-request-request-v1.json", &req)
		if err := req.Validate(); err != nil {
			t.Errorf("create request: %v", err)
		}
		var set JoinSettingsV1
		decodeFixture(t, "join-settings-v1-link-requests.json", &set)
		if err := set.Validate(); err != nil {
			t.Errorf("join settings: %v", err)
		}
		for _, f := range []string{"put-join-settings-request-v1-link-requests.json", "put-join-settings-request-v1-link-requests-off.json"} {
			var put PutJoinSettingsRequestV1
			decodeFixture(t, f, &put)
			if err := put.Validate(); err != nil {
				t.Errorf("%s: %v", f, err)
			}
		}
		for _, f := range []string{"member-link-request-v1.json", "member-link-request-v1-braked.json", "member-link-request-v1-approved.json", "member-link-request-v1-claimed.json"} {
			var r MemberLinkRequestV1
			decodeFixture(t, f, &r)
			if !r.State.Valid() {
				t.Errorf("%s: state %q is not in the vocabulary", f, r.State)
			}
		}
	})
}

func TestCreateMemberLinkRequestValidate(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	tests := []struct {
		name    string
		req     CreateMemberLinkRequestRequestV1
		wantErr string
	}{
		{name: "empty takes the bounds"},
		{name: "one use for an hour", req: CreateMemberLinkRequestRequestV1{MaxUses: n(1), ExpiresInSeconds: n(MinMemberLinkRequestExpirySeconds)}},
		{name: "the bounds", req: CreateMemberLinkRequestRequestV1{MaxUses: n(MaxMemberLinkRequestUses), ExpiresInSeconds: n(MaxMemberLinkRequestExpirySeconds)}},
		{name: "a note at the most", req: CreateMemberLinkRequestRequestV1{Note: strings.Repeat("é", MaxMemberLinkRequestNoteChars)}},
		{name: "zero uses", req: CreateMemberLinkRequestRequestV1{MaxUses: n(0)}, wantErr: "max_uses"},
		{name: "six uses", req: CreateMemberLinkRequestRequestV1{MaxUses: n(MaxMemberLinkRequestUses + 1)}, wantErr: "max_uses"},
		{name: "past seven days", req: CreateMemberLinkRequestRequestV1{ExpiresInSeconds: n(MaxMemberLinkRequestExpirySeconds + 1)}, wantErr: "expires_in_seconds"},
		{name: "under an hour", req: CreateMemberLinkRequestRequestV1{ExpiresInSeconds: n(MinMemberLinkRequestExpirySeconds - 1)}, wantErr: "expires_in_seconds"},
		{name: "a note too long", req: CreateMemberLinkRequestRequestV1{Note: strings.Repeat("a", MaxMemberLinkRequestNoteChars+1)}, wantErr: "note"},
		{name: "a newline in the note", req: CreateMemberLinkRequestRequestV1{Note: "a\nApproved by the owner"}, wantErr: "control character"},
		{name: "invalid UTF-8", req: CreateMemberLinkRequestRequestV1{Note: "\xff"}, wantErr: "UTF-8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Validate() = %v, want an error naming %q", err, tt.wantErr)
			}
		})
	}
	var empty CreateMemberLinkRequestRequestV1
	if got := empty.EffectiveMaxUses(); got != MaxMemberLinkRequestUses {
		t.Errorf("EffectiveMaxUses() = %d, want %d", got, MaxMemberLinkRequestUses)
	}
	if got := empty.EffectiveExpiresInSeconds(); got != MaxMemberLinkRequestExpirySeconds {
		t.Errorf("EffectiveExpiresInSeconds() = %d, want %d", got, MaxMemberLinkRequestExpirySeconds)
	}
}

// A request never carries a code: the code is in the claim's answer only.
func TestMemberLinkRequestHasNoSecretFields(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(MemberLinkRequestV1{}), reflect.TypeOf(MemberLinkRequestListV1{}), reflect.TypeOf(CreateMemberLinkRequestRequestV1{})} {
		for i := range typ.NumField() {
			tag := typ.Field(i).Tag.Get("json")
			if strings.Contains(tag, "code") || strings.Contains(tag, "hash") || strings.Contains(tag, "token") {
				t.Errorf("%s.%s has json tag %q: no request shape carries a secret", typ.Name(), typ.Field(i).Name, tag)
			}
		}
	}
	// An empty list is an array, never null.
	raw, err := json.Marshal(MemberLinkRequestListV1{Requests: []MemberLinkRequestV1{}})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"requests":[],"requests_on":false}` {
		t.Errorf("empty list = %s", raw)
	}
}

// The new codes and audit actions are spelled as the design names them.
func TestMemberLinkRequestNames(t *testing.T) {
	want := map[string]string{
		ErrorCodeLinkRequestsOff:         "link_requests_off",
		ErrorCodeLinkRequestNotNeeded:    "link_request_not_needed",
		ErrorCodeLinkRequestOpen:         "link_request_open",
		ErrorCodeLinkRequestNotFound:     "link_request_not_found",
		AuditActionLinkRequested:         "link_requested",
		AuditActionLinkRequestClaimed:    "link_request_claimed",
		AuditActionLinkRequestChannelSet: "link_request_channel_set",
	}
	for got, w := range want {
		if got != w {
			t.Errorf("name %q, want %q", got, w)
		}
	}
	states := Vocabularies["MemberLinkRequestState"]
	sorted := append([]string(nil), states...)
	sort.Strings(sorted)
	if !reflect.DeepEqual(sorted, []string{"approved", "claimed", "expired", "pending", "refused"}) {
		t.Errorf("MemberLinkRequestState = %v", states)
	}
}

// Setting the link-request channel: 0 clears it, a positive id names it,
// and a request naming nothing else is still a change.
func TestPutJoinSettingsLinkRequestChannel(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	cur := DefaultJoinSettings()
	cur.LinkRequestChannelID = n(4)
	if got := (PutJoinSettingsRequestV1{LinkRequestChannelID: n(0)}).Apply(cur).LinkRequestChannelID; got != nil {
		t.Errorf("0 left channel %d named", *got)
	}
	if got := (PutJoinSettingsRequestV1{LinkRequestChannelID: n(9)}).Apply(cur).LinkRequestChannelID; got == nil || *got != 9 {
		t.Errorf("9 named %v", got)
	}
	if got := (PutJoinSettingsRequestV1{JoiningPaused: new(bool)}).Apply(cur).LinkRequestChannelID; got == nil || *got != 4 {
		t.Errorf("an unrelated change moved the channel to %v", got)
	}
	if err := (PutJoinSettingsRequestV1{LinkRequestChannelID: n(-1)}).Validate(); err == nil {
		t.Error("a negative id validated")
	}
	if err := (PutJoinSettingsRequestV1{LinkRequestChannelID: n(0)}).Validate(); err != nil {
		t.Errorf("0 alone: %v", err)
	}
	bad := DefaultJoinSettings()
	bad.LinkRequestChannelID = n(0)
	if err := bad.Validate(); err == nil {
		t.Error("settings naming channel 0 validated")
	}
}
