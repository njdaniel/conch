package schema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The wire shapes of temporary rooms (Permissions V2 B3, issue #3231): all
// additive, so no published fixture changes and no version moves.

func TestTemporaryRoomGoldenFixtures(t *testing.T) {
	for _, tt := range []struct {
		file string
		new  func() any
	}{
		{"temporary-room-settings-v1.json", func() any { return new(TemporaryRoomSettingsV1) }},
		{"temporary-room-settings-v1-enabled.json", func() any { return new(TemporaryRoomSettingsV1) }},
		{"temporary-room-settings-v1-open.json", func() any { return new(TemporaryRoomSettingsV1) }},
		{"temporary-room-settings-v1-none-open.json", func() any { return new(TemporaryRoomSettingsV1) }},
		{"put-temporary-room-settings-request-v1.json", func() any { return new(PutTemporaryRoomSettingsRequestV1) }},
		{"put-temporary-room-settings-request-v1-enabled.json", func() any { return new(PutTemporaryRoomSettingsRequestV1) }},
		{"put-temporary-room-settings-request-v1-grace.json", func() any { return new(PutTemporaryRoomSettingsRequestV1) }},
		{"temporary-room-template-v1.json", func() any { return new(TemporaryRoomTemplateV1) }},
		{"temporary-room-template-v1-invite-only.json", func() any { return new(TemporaryRoomTemplateV1) }},
		{"temporary-room-template-v1-empty.json", func() any { return new(TemporaryRoomTemplateV1) }},
		{"create-temporary-room-request-v1.json", func() any { return new(CreateTemporaryRoomRequestV1) }},
		{"create-temporary-room-request-v1-empty.json", func() any { return new(CreateTemporaryRoomRequestV1) }},
		{"put-temporary-room-request-v1.json", func() any { return new(PutTemporaryRoomRequestV1) }},
		{"put-temporary-room-request-v1-invite-only.json", func() any { return new(PutTemporaryRoomRequestV1) }},
		{"put-temporary-room-owner-request-v1.json", func() any { return new(PutTemporaryRoomOwnerRequestV1) }},
		// The channel shapes: a lobby, a room, an ownerless room, on each
		// shape that carries `posting`, and the settings that mark a lobby.
		{"channel-v0-lobby.json", func() any { return new(ChannelV0) }},
		{"channel-v0-temporary.json", func() any { return new(ChannelV0) }},
		{"channel-v0-temporary-ownerless.json", func() any { return new(ChannelV0) }},
		{"channel-v1-temporary.json", func() any { return new(ChannelDocV1) }},
		{"channel-v1-lobby.json", func() any { return new(ChannelDocV1) }},
		{"channel-listing-v1-temporary.json", func() any { return new(ChannelListingV1) }},
		{"channel-listing-v1-lobby.json", func() any { return new(ChannelListingV1) }},
		{"channel-settings-request-v1-lobby.json", func() any { return new(ChannelSettingsRequestV1) }},
		{"channel-settings-request-v1-lobby-off.json", func() any { return new(ChannelSettingsRequestV1) }},
		{"channel-settings-request-v1-template.json", func() any { return new(ChannelSettingsRequestV1) }},
		{"channel-settings-request-v1-template-clear.json", func() any { return new(ChannelSettingsRequestV1) }},
		{"channel-settings-response-v1-lobby.json", func() any { return new(ChannelSettingsResponseV1) }},
		{"create-channel-response-v1-temporary.json", func() any { return new(CreateChannelResponseV1) }},
		// The limits block with the four quotas, and a write of them.
		{"permissions-response-v1-limits-temporary-rooms.json", func() any { return new(PermissionsResponseV1) }},
		{"put-permissions-request-v1-limits-temporary-rooms.json", func() any { return new(PutPermissionsRequestV1) }},
		// The five error codes.
		{"error-temporary-rooms-off.json", func() any { return new(Error) }},
		{"error-temporary-room-quota.json", func() any { return new(Error) }},
		{"error-room-full.json", func() any { return new(Error) }},
		{"error-temporary-room-not-allowed.json", func() any { return new(Error) }},
		{"error-temporary-rooms-live.json", func() any { return new(Error) }},
		// A row for each audit action. The detail of each is an example:
		// detail is free text.
		{"audit-event-v1-temporary-room-created.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-temporary-room-owner-changed.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-temporary-room-access-changed.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-temporary-room-closed.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-temporary-room-settings-changed.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-temporary-room-purged.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-temporary-room-read.json", func() any { return new(AuditEventV1) }},
	} {
		t.Run(tt.file, func(t *testing.T) { assertGoldenFixture(t, tt.file, tt.new) })
	}
}

// Each fixture that has a Validate is a valid document, and each carries
// what it exists to show.
func TestTemporaryRoomFixturesValidate(t *testing.T) {
	validators := map[string]interface{ Validate() error }{
		"temporary-room-settings-v1.json":                        new(TemporaryRoomSettingsV1),
		"temporary-room-settings-v1-enabled.json":                new(TemporaryRoomSettingsV1),
		"temporary-room-settings-v1-open.json":                   new(TemporaryRoomSettingsV1),
		"temporary-room-settings-v1-none-open.json":              new(TemporaryRoomSettingsV1),
		"put-temporary-room-settings-request-v1.json":            new(PutTemporaryRoomSettingsRequestV1),
		"put-temporary-room-settings-request-v1-enabled.json":    new(PutTemporaryRoomSettingsRequestV1),
		"put-temporary-room-settings-request-v1-grace.json":      new(PutTemporaryRoomSettingsRequestV1),
		"temporary-room-template-v1.json":                        new(TemporaryRoomTemplateV1),
		"temporary-room-template-v1-invite-only.json":            new(TemporaryRoomTemplateV1),
		"temporary-room-template-v1-empty.json":                  new(TemporaryRoomTemplateV1),
		"create-temporary-room-request-v1.json":                  new(CreateTemporaryRoomRequestV1),
		"create-temporary-room-request-v1-empty.json":            new(CreateTemporaryRoomRequestV1),
		"put-temporary-room-request-v1.json":                     new(PutTemporaryRoomRequestV1),
		"put-temporary-room-request-v1-invite-only.json":         new(PutTemporaryRoomRequestV1),
		"put-temporary-room-owner-request-v1.json":               new(PutTemporaryRoomOwnerRequestV1),
		"channel-v1-temporary.json":                              new(ChannelDocV1),
		"channel-v1-lobby.json":                                  new(ChannelDocV1),
		"channel-settings-request-v1-lobby.json":                 new(ChannelSettingsRequestV1),
		"channel-settings-request-v1-lobby-off.json":             new(ChannelSettingsRequestV1),
		"channel-settings-request-v1-template.json":              new(ChannelSettingsRequestV1),
		"channel-settings-request-v1-template-clear.json":        new(ChannelSettingsRequestV1),
		"put-permissions-request-v1-limits-temporary-rooms.json": new(PutPermissionsRequestV1),
	}
	for file, v := range validators {
		readFixture(t, file, v)
		if err := v.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", file, err)
		}
	}

	var room ChannelV0
	readFixture(t, "channel-v0-temporary.json", &room)
	if !room.Temporary || room.LobbyID != 21 || room.RoomOwnerID != 5 || room.Capacity != 8 || room.TemporaryRoomLobby {
		t.Errorf("room = %+v, want a temporary room from lobby 21 owned by 5 with capacity 8", room)
	}
	room = ChannelV0{}
	readFixture(t, "channel-v0-temporary-ownerless.json", &room)
	if !room.Temporary || room.RoomOwnerID != 0 {
		t.Errorf("ownerless room = %+v, want temporary with no owner", room)
	}
	var lobby ChannelV0
	readFixture(t, "channel-v0-lobby.json", &lobby)
	if !lobby.TemporaryRoomLobby || lobby.TemporaryRoomTemplate == nil || lobby.TemporaryRoomTemplate.Validate() != nil {
		t.Errorf("lobby = %+v, want a lobby with a valid template", lobby)
	}

	var limits PermissionsResponseV1
	readFixture(t, "permissions-response-v1-limits-temporary-rooms.json", &limits)
	// Every limit once, the quotas last.
	every := PermissionLimits
	if tail := every[len(every)-len(TemporaryRoomLimits):]; !reflect.DeepEqual(tail, TemporaryRoomLimits) {
		t.Errorf("PermissionLimits ends with %q, want %q", tail, TemporaryRoomLimits)
	}
	if len(limits.Limits) != len(every) {
		t.Fatalf("%d limits, want every limit once (%d)", len(limits.Limits), len(every))
	}
	for i, l := range limits.Limits {
		if l.Limit != every[i] {
			t.Errorf("limits[%d] = %s, want %s", i, l.Limit, every[i])
		}
	}

	for file, want := range map[string]string{
		"error-temporary-rooms-off.json":        ErrorCodeTemporaryRoomsOff,
		"error-temporary-room-quota.json":       ErrorCodeTemporaryRoomQuota,
		"error-room-full.json":                  ErrorCodeRoomFull,
		"error-temporary-room-not-allowed.json": ErrorCodeTemporaryRoomNotAllowed,
		"error-temporary-rooms-live.json":       ErrorCodeTemporaryRoomsLive,
	} {
		var e Error
		readFixture(t, file, &e)
		if e.Code != want {
			t.Errorf("%s: code %q, want %q", file, e.Code, want)
		}
	}
	for file, want := range map[string]string{
		"audit-event-v1-temporary-room-created.json":          AuditActionTemporaryRoomCreated,
		"audit-event-v1-temporary-room-owner-changed.json":    AuditActionTemporaryRoomOwnerChanged,
		"audit-event-v1-temporary-room-access-changed.json":   AuditActionTemporaryRoomAccessChanged,
		"audit-event-v1-temporary-room-closed.json":           AuditActionTemporaryRoomClosed,
		"audit-event-v1-temporary-room-settings-changed.json": AuditActionTemporaryRoomSettingsChanged,
		"audit-event-v1-temporary-room-purged.json":           AuditActionTemporaryRoomPurged,
		"audit-event-v1-temporary-room-read.json":             AuditActionTemporaryRoomRead,
	} {
		var e AuditEventV1
		readFixture(t, file, &e)
		if e.Action != want {
			t.Errorf("%s: action %q, want %q", file, e.Action, want)
		}
		if err := e.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v", file, err)
		}
	}
}

func TestTemporaryRoomVocabularies(t *testing.T) {
	for name, want := range map[string][]string{
		"TemporaryRoomAccess":            {"member_visible", "invite_only"},
		"TemporaryRoomOwnerChangeReason": {"owner_left", "owner_ineligible", "owner_banned", "reassigned", "none_eligible", "filled"},
		"TemporaryRoomCloseReason":       {"empty", "ended", "feature_off", "reconciled"},
		"PermissionLimit": {"member_link_allowance", "member_links_per_hour", "channels_per_day", "channels_per_member",
			"temporary_rooms_owned_per_person", "temporary_room_creations_per_hour", "temporary_rooms_at_once", "temporary_room_max_capacity"},
	} {
		if got := Vocabularies[name]; !reflect.DeepEqual(got, want) {
			t.Errorf("Vocabularies[%s] = %q, want %q", name, got, want)
		}
	}
	for _, l := range PermissionLimits {
		if !l.Valid() {
			t.Errorf("PermissionLimit(%q).Valid() = false", l)
		}
	}
	for _, a := range Vocabularies["TemporaryRoomAccess"] {
		if !TemporaryRoomAccess(a).Valid() {
			t.Errorf("TemporaryRoomAccess(%q).Valid() = false", a)
		}
	}
	for _, r := range Vocabularies["TemporaryRoomOwnerChangeReason"] {
		if !TemporaryRoomOwnerChangeReason(r).Valid() {
			t.Errorf("TemporaryRoomOwnerChangeReason(%q).Valid() = false", r)
		}
	}
	for _, r := range Vocabularies["TemporaryRoomCloseReason"] {
		if !TemporaryRoomCloseReason(r).Valid() {
			t.Errorf("TemporaryRoomCloseReason(%q).Valid() = false", r)
		}
	}
	for _, bad := range []string{"", "Invite_Only", "private", "public"} {
		if TemporaryRoomAccess(bad).Valid() {
			t.Errorf("TemporaryRoomAccess(%q).Valid() = true", bad)
		}
	}
	for _, bad := range []string{"", "left", "Owner_Left", "none"} {
		if TemporaryRoomOwnerChangeReason(bad).Valid() {
			t.Errorf("TemporaryRoomOwnerChangeReason(%q).Valid() = true", bad)
		}
	}
	for _, bad := range []string{"", "closed", "Empty", "feature-off"} {
		if TemporaryRoomCloseReason(bad).Valid() {
			t.Errorf("TemporaryRoomCloseReason(%q).Valid() = true", bad)
		}
	}
}

// The compiled defaults are the numbers of 03-design.md §6.6.
func TestTemporaryRoomLimitDefaults(t *testing.T) {
	if DefaultTemporaryRoomsOwnedPerPerson != 1 || DefaultTemporaryRoomCreationsPerHour != 6 ||
		DefaultTemporaryRoomsAtOnce != 20 || DefaultTemporaryRoomMaxCapacity != 25 || DefaultTemporaryRoomGraceSeconds != 60 {
		t.Error("a temporary-room default moved: want 1, 6, 20, 25 and 60 s")
	}
}

func TestTemporaryRoomSettingsValidate(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	yes := true
	for _, tt := range []struct {
		name    string
		v       interface{ Validate() error }
		wantErr string
	}{
		{"settings, the default", TemporaryRoomSettingsV1{GraceSeconds: 60}, ""},
		{"settings, lowest grace", TemporaryRoomSettingsV1{GraceSeconds: 1}, ""},
		{"settings, highest grace", TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, ""},
		{"settings, rooms open", TemporaryRoomSettingsV1{GraceSeconds: 60, Available: true, RoomsOpen: new(int64(0))}, ""},
		{"settings, fewer than no rooms open", TemporaryRoomSettingsV1{GraceSeconds: 60, Available: true, RoomsOpen: new(int64(-1))}, "rooms_open must not be negative"},
		{"settings, no grace", TemporaryRoomSettingsV1{}, "grace_seconds must be from 1 to 600"},
		{"settings, grace past the most", TemporaryRoomSettingsV1{GraceSeconds: 601}, "grace_seconds must be from 1 to 600"},
		{"put, enabled", PutTemporaryRoomSettingsRequestV1{Enabled: &yes}, ""},
		{"put, grace 1", PutTemporaryRoomSettingsRequestV1{GraceSeconds: n(1)}, ""},
		{"put, grace 600", PutTemporaryRoomSettingsRequestV1{GraceSeconds: n(600)}, ""},
		{"put, nothing", PutTemporaryRoomSettingsRequestV1{}, "changes no temporary-room setting"},
		{"put, grace 0", PutTemporaryRoomSettingsRequestV1{GraceSeconds: n(0)}, "grace_seconds must be from 1 to 600"},
		{"put, grace -1", PutTemporaryRoomSettingsRequestV1{GraceSeconds: n(-1)}, "grace_seconds must be from 1 to 600"},
		{"put, grace 601", PutTemporaryRoomSettingsRequestV1{Enabled: &yes, GraceSeconds: n(601)}, "grace_seconds must be from 1 to 600"},
	} {
		t.Run(tt.name, func(t *testing.T) { assertValidation(t, tt.v.Validate(), tt.wantErr) })
	}
}

func TestTemporaryRoomShapesValidate(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	str := func(s string) *string { return &s }
	acc := func(a TemporaryRoomAccess) *TemporaryRoomAccess { return &a }
	long := strings.Repeat("a", MaxTemporaryRoomNameLength)
	for _, tt := range []struct {
		name    string
		v       interface{ Validate() error }
		wantErr string
	}{
		{"template, empty", TemporaryRoomTemplateV1{}, ""},
		{"template, full", TemporaryRoomTemplateV1{NamePattern: "{owner}'s room", DefaultCapacity: n(8), DefaultAccess: TemporaryRoomInviteOnly}, ""},
		{"template, longest pattern", TemporaryRoomTemplateV1{NamePattern: long}, ""},
		{"template, pattern too long", TemporaryRoomTemplateV1{NamePattern: long + "a"}, "name_pattern must be at most 100 characters"},
		{"template, blank pattern", TemporaryRoomTemplateV1{NamePattern: "  "}, "name_pattern must not be blank"},
		{"template, padded pattern", TemporaryRoomTemplateV1{NamePattern: " room"}, "must not begin or end with whitespace"},
		{"template, control character", TemporaryRoomTemplateV1{NamePattern: "a\nb"}, "control characters"},
		{"template, capacity 1", TemporaryRoomTemplateV1{DefaultCapacity: n(1)}, ""},
		{"template, capacity most", TemporaryRoomTemplateV1{DefaultCapacity: n(MaxPermissionLimitValue)}, ""},
		{"template, capacity 0", TemporaryRoomTemplateV1{DefaultCapacity: n(0)}, "default_capacity must be from 1 to 1000000"},
		{"template, capacity past the most", TemporaryRoomTemplateV1{DefaultCapacity: n(MaxPermissionLimitValue + 1)}, "default_capacity must be from 1 to 1000000"},
		{"template, unknown access", TemporaryRoomTemplateV1{DefaultAccess: "public"}, "access must be one of: member_visible, invite_only"},

		{"create, empty", CreateTemporaryRoomRequestV1{}, ""},
		{"create, full", CreateTemporaryRoomRequestV1{Name: "Game night", Access: TemporaryRoomMemberVisible, Capacity: n(6)}, ""},
		{"create, longest name", CreateTemporaryRoomRequestV1{Name: long}, ""},
		{"create, name too long", CreateTemporaryRoomRequestV1{Name: long + "a"}, "name must be at most 100 characters"},
		{"create, blank name", CreateTemporaryRoomRequestV1{Name: " "}, "name must not be blank"},
		{"create, capacity 1", CreateTemporaryRoomRequestV1{Capacity: n(1)}, ""},
		{"create, capacity 0", CreateTemporaryRoomRequestV1{Capacity: n(0)}, "capacity must be from 1 to 1000000"},
		{"create, capacity past the most", CreateTemporaryRoomRequestV1{Capacity: n(MaxPermissionLimitValue + 1)}, "capacity must be from 1 to 1000000"},
		{"create, unknown access", CreateTemporaryRoomRequestV1{Access: "Invite_Only"}, "access must be one of"},

		{"put, name", PutTemporaryRoomRequestV1{Name: str("Late night")}, ""},
		{"put, capacity", PutTemporaryRoomRequestV1{Capacity: n(MaxPermissionLimitValue)}, ""},
		{"put, access", PutTemporaryRoomRequestV1{Access: acc(TemporaryRoomInviteOnly)}, ""},
		{"put, nothing", PutTemporaryRoomRequestV1{}, "changes no temporary room setting"},
		{"put, empty name", PutTemporaryRoomRequestV1{Name: str("")}, "name must not be blank"},
		{"put, name too long", PutTemporaryRoomRequestV1{Name: str(long + "a")}, "name must be at most 100 characters"},
		{"put, capacity 0", PutTemporaryRoomRequestV1{Capacity: n(0)}, "capacity must be from 1 to 1000000"},
		{"put, capacity past the most", PutTemporaryRoomRequestV1{Capacity: n(MaxPermissionLimitValue + 1)}, "capacity must be from 1 to 1000000"},
		{"put, empty access", PutTemporaryRoomRequestV1{Access: acc("")}, "access must be one of"},
		{"put, unknown access", PutTemporaryRoomRequestV1{Access: acc("public")}, "access must be one of"},

		{"owner, a principal", PutTemporaryRoomOwnerRequestV1{PrincipalID: 12}, ""},
		{"owner, none", PutTemporaryRoomOwnerRequestV1{}, "principal_id must be positive"},
		{"owner, negative", PutTemporaryRoomOwnerRequestV1{PrincipalID: -3}, "principal_id must be positive"},
	} {
		t.Run(tt.name, func(t *testing.T) { assertValidation(t, tt.v.Validate(), tt.wantErr) })
	}
}

// The lobby flag and template count as a change in the channel settings, and
// the template is held to its rules there.
func TestChannelSettingsLobbyValidate(t *testing.T) {
	yes := true
	for _, tt := range []struct {
		name    string
		r       ChannelSettingsRequestV1
		wantErr string
	}{
		{"lobby", ChannelSettingsRequestV1{TemporaryRoomLobby: &yes}, ""},
		{"template", ChannelSettingsRequestV1{TemporaryRoomTemplate: &TemporaryRoomTemplateV1{NamePattern: "Room"}}, ""},
		{"empty template clears", ChannelSettingsRequestV1{TemporaryRoomTemplate: &TemporaryRoomTemplateV1{}}, ""},
		{"bad template", ChannelSettingsRequestV1{TemporaryRoomTemplate: &TemporaryRoomTemplateV1{DefaultAccess: "x"}}, "access must be one of"},
		{"still nothing", ChannelSettingsRequestV1{}, "changes no setting"},
	} {
		t.Run(tt.name, func(t *testing.T) { assertValidation(t, tt.r.Validate(), tt.wantErr) })
	}
}

// A decode of every pre-existing channel shape is unchanged: the new fields
// are absent, and marshalling a channel that has none writes none of them.
func TestChannelTemporaryFieldsAreOptional(t *testing.T) {
	for _, tt := range []struct {
		name string
		v    any
	}{
		{"ChannelV0", ChannelV0{ID: 1, Name: "x"}},
		{"ChannelListingV1", ChannelListingV1{ID: 1, Name: "x"}},
		{"ChannelDocV1", ChannelDocV1{Schema: ChannelSchemaV1, ChannelID: 1, Name: "x"}},
		{"ChannelSettingsRequestV1", ChannelSettingsRequestV1{}},
	} {
		b, err := json.Marshal(tt.v)
		if err != nil {
			t.Fatal(err)
		}
		got := string(b)
		for _, key := range []string{"temporary", "lobby_id", "room_owner_id", "capacity", "temporary_room_lobby", "temporary_room_template"} {
			if strings.Contains(got, `"`+key+`"`) {
				t.Errorf("%s marshals %q without a room: %s", tt.name, key, got)
			}
		}
	}
}
