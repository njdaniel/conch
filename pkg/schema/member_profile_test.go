package schema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The wire shapes of member profiles (Permissions V2 B6, issue #3159): all
// additive, so no published fixture changes and no version moves.

func TestMemberProfileGoldenFixtures(t *testing.T) {
	for _, tt := range []struct {
		file string
		new  func() any
	}{
		// A server that chose Private: its cells, its cap of 0, the label
		// and every choosable profile.
		{"permissions-response-v1-profile.json", func() any { return new(PermissionsResponseV1) }},
		{"put-permissions-request-v1-profile.json", func() any { return new(PutPermissionsRequestV1) }},
		// A profile choice as the admin door stores it: with its expansion.
		{"put-permissions-request-v1-profile-values.json", func() any { return new(PutPermissionsRequestV1) }},
		// The admin door's get_permissions output: the route's body,
		// verbatim, so it carries the label too.
		{"admin-action-result-v1-get-permissions-profile.json", func() any { return new(AdminActionResultV1) }},
	} {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

// The fixtures are valid and carry what they exist to show.
func TestMemberProfileFixturesValidate(t *testing.T) {
	var r PermissionsResponseV1
	readFixture(t, "permissions-response-v1-profile.json", &r)
	if r.Profile != ProfilePrivate || len(r.Profiles) != len(MemberProfiles) {
		t.Fatalf("profile %q, %d profiles", r.Profile, len(r.Profiles))
	}
	for i, p := range r.Profiles {
		if p.Profile != MemberProfiles[i] {
			t.Errorf("profiles[%d] = %s, want %s", i, p.Profile, MemberProfiles[i])
		}
		if err := p.validate(); err != nil {
			t.Errorf("profiles[%d]: %v", i, err)
		}
	}
	for _, file := range []string{"put-permissions-request-v1-profile.json", "put-permissions-request-v1-profile-values.json"} {
		var req PutPermissionsRequestV1
		readFixture(t, file, &req)
		if err := req.Validate(); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
	var door AdminActionResultV1
	readFixture(t, "admin-action-result-v1-get-permissions-profile.json", &door)
	var inner PermissionsResponseV1
	if err := json.Unmarshal(door.Result, &inner); err != nil || inner.Profile != ProfilePrivate {
		t.Errorf("door result profile %q, %v", inner.Profile, err)
	}
}

func TestPutPermissionsProfileValidate(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	values := func(p MemberProfile, member []Permission, limits ...PermissionLimitChangeV1) *MemberProfileV1 {
		return &MemberProfileV1{Profile: p, Member: member, Limits: limits}
	}
	cap25 := PermissionLimitChangeV1{Limit: LimitChannelsPerMember, Value: n(25)}
	for _, tt := range []struct {
		name    string
		req     PutPermissionsRequestV1
		wantErr string
	}{
		{"private", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate}, ""},
		{"community", PutPermissionsRequestV1{Revision: 1, Profile: ProfileCommunity}, ""},
		{"workplace with its values", PutPermissionsRequestV1{Revision: 1, Profile: ProfileWorkplace,
			ProfileValues: values(ProfileWorkplace, []Permission{PermUseVoice}, cap25)}, ""},
		{"custom is never chosen", PutPermissionsRequestV1{Revision: 1, Profile: ProfileCustom}, "profile must be one of: private, community, workplace"},
		{"an unknown profile", PutPermissionsRequestV1{Revision: 1, Profile: "family"}, "profile must be one of"},
		{"a profile with changes", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate,
			Changes: []PermissionChangeV1{{Permission: PermUseVoice, Role: PermissionRoleMember}}}, "exactly one of changes, preset, limits and profile"},
		{"a profile with a preset", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate, Preset: PresetPersonal}, "exactly one of"},
		{"a profile with limits", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate, Limits: []PermissionLimitChangeV1{cap25}}, "exactly one of"},
		{"values alone", PutPermissionsRequestV1{Revision: 1, Preset: PresetGroup, ProfileValues: values(ProfileCommunity, nil)}, "profile_values is given only with profile"},
		{"values for another profile", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate, ProfileValues: values(ProfileWorkplace, nil)}, "profile_values.profile must be the profile chosen"},
		{"values naming an operator permission", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate,
			ProfileValues: values(ProfilePrivate, []Permission{PermManageMembers})}, "profile_values.member[0] must be a member permission"},
		{"values naming a cell twice", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate,
			ProfileValues: values(ProfilePrivate, []Permission{PermUseVoice, PermUseVoice})}, "names use_voice a second time"},
		{"values clearing a limit", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate,
			ProfileValues: values(ProfilePrivate, nil, PermissionLimitChangeV1{Limit: LimitChannelsPerMember, Clear: true})}, "profile_values.limits[0] must give a value"},
		{"values with an unknown limit", PutPermissionsRequestV1{Revision: 1, Profile: ProfilePrivate,
			ProfileValues: values(ProfilePrivate, nil, PermissionLimitChangeV1{Limit: "rooms", Value: n(1)})}, "profile_values.limits[0].limit must be one of"},
		{"no revision", PutPermissionsRequestV1{Profile: ProfilePrivate}, "revision must be positive"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.req.Validate(), tt.wantErr)
		})
	}
}

// D-B6-2: a preset names the nearest profile.
func TestPresetProfile(t *testing.T) {
	for p, want := range map[PermissionPreset]MemberProfile{
		PresetGroup: ProfileCommunity, PresetPersonal: ProfilePrivate, "team": "",
	} {
		if got := p.Profile(); got != want {
			t.Errorf("%q.Profile() = %q, want %q", p, got, want)
		}
	}
	for _, name := range Vocabularies["PermissionPreset"] {
		if !PermissionPreset(name).Profile().Choosable() {
			t.Errorf("preset %s names no choosable profile", name)
		}
	}
}

// The profile fields are optional: an answer without them is byte for byte
// what it was, and a document from before B6 reads no profile.
func TestMemberProfileOptional(t *testing.T) {
	raw, err := json.Marshal(PermissionsResponseV1{Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "profile") {
		t.Errorf("Marshal = %s, want profile and profiles omitted when unset", raw)
	}
	var before PermissionsResponseV1
	readFixture(t, "permissions-response-v1-limits.json", &before)
	if before.Profile != "" || before.Profiles != nil {
		t.Errorf("a document from before B6 reads profile %q, %d profiles", before.Profile, len(before.Profiles))
	}
	raw, err = json.Marshal(MemberProfileV1{Profile: ProfilePrivate})
	if err != nil || string(raw) != `{"profile":"private","member":[],"limits":[]}` {
		t.Errorf("MemberProfileV1 = %s, %v; want empty lists, never null", raw, err)
	}
	var later PermissionsResponseV1
	if err := json.Unmarshal([]byte(`{"revision":1,"rows":[],"presets":[],"editable":[],"warnings":[],"updated_at":"2026-12-22T09:00:00.000Z","profile":"studio"}`), &later); err != nil || later.Profile != "studio" {
		t.Errorf("a later profile reads %q, %v", later.Profile, err)
	}
	if TSVocabularyModes["MemberProfile"] != TSTolerant {
		t.Error("MemberProfile is strict; its contract says a client shows a profile it does not know by its name")
	}
	if want := []string{"private", "community", "workplace", "custom"}; !reflect.DeepEqual(Vocabularies["MemberProfile"], want) {
		t.Errorf("Vocabularies[MemberProfile] = %q, want %q", Vocabularies["MemberProfile"], want)
	}
	for _, p := range []MemberProfile{ProfilePrivate, ProfileCommunity, ProfileWorkplace, ProfileCustom} {
		if !p.Valid() || p.Choosable() == (p == ProfileCustom) {
			t.Errorf("%s: valid %v choosable %v", p, p.Valid(), p.Choosable())
		}
	}
}
