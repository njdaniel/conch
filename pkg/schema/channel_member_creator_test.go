package schema

import "testing"

// The creator marker of issue #3257 (Permissions V2 B7a-8, D-B7-7): an
// additive optional boolean, so no published fixture changes.
func TestChannelMemberCreatorFixture(t *testing.T) {
	assertGoldenFixture(t, "channel-member-v1-creator.json", func() any { return new(ChannelMemberV1) })
	var m ChannelMemberV1
	readFixture(t, "channel-member-v1-creator.json", &m)
	if !m.Creator {
		t.Error("creator = false, want true")
	}
}

func TestChannelMemberCreatorValidate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		kind    PrincipalKind
		creator bool
		wantErr bool
	}{
		{"human creator", PrincipalHuman, true, false},
		{"human not creator", PrincipalHuman, false, false},
		{"agent creator refused", PrincipalAgent, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var m ChannelMemberV1
			readFixture(t, "channel-member-v1-creator.json", &m)
			m.Kind, m.Creator = tt.kind, tt.creator
			m.CanDecide, m.Manages, m.Role = nil, nil, ""
			d := ChannelMembersV1{Schema: ChannelMembersSchemaV1, ChannelID: 1, Members: []ChannelMemberV1{m}}
			if err := d.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
