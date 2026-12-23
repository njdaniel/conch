package schema

import (
	"encoding/json"
	"testing"
)

// The dry-run answers (Permissions V2 B7a, issue #3250): additive, so no
// published fixture changes and no version moves.

func TestPermissionDryRunGoldenFixtures(t *testing.T) {
	for _, tt := range []struct {
		file string
		new  func() any
	}{
		// A profile chosen in a dry run: the document it would leave, a
		// maker the caller cannot see counted, not named, and the cap.
		{"permissions-dry-run-response-v1.json", func() any { return new(PermissionsDryRunResponseV1) }},
		// The voice brake: one person's voice, share and camera, live.
		{"principal-brake-dry-run-response-v1.json", func() any { return new(PrincipalBrakeDryRunResponseV1) }},
		// The invite brake: the person's open links, its maker unseen.
		{"principal-brake-dry-run-response-v1-invite.json", func() any { return new(PrincipalBrakeDryRunResponseV1) }},
	} {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

// Nil lists are written as [], never null, so a client never meets null
// where it reads a list.
func TestPermissionConsequencesNilListsMarshalEmpty(t *testing.T) {
	for _, tt := range []struct {
		name string
		v    any
		want string
	}{
		{"people", PermissionPeopleV1{}, `{"count":0,"named":[],"others":0}`},
		{"links", PermissionLinksConsequenceV1{}, `{"links":0,"makers":{"count":0,"named":[],"others":0}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.v)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
	got, err := json.Marshal(PermissionConsequencesV1{})
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]json.RawMessage
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatal(err)
	}
	if string(back["limits"]) != "[]" || string(back["lose_voice"]) != `{"count":0,"named":[],"others":0}` {
		t.Errorf("zero consequences = %s", got)
	}
	if _, ok := back["profile"]; ok {
		t.Errorf("an unchanged profile is written: %s", got)
	}
}
