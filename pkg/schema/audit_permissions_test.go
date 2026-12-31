package schema

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPermissionAuditGoldenFixtures(t *testing.T) {
	for _, file := range []string{
		"permission-audit-page-v1.json",
		"permission-audit-page-v1-empty.json",
		"permission-audit-page-v1-no-activity.json",
		"permission-audit-page-v1-rooms-open.json",
	} {
		t.Run(file, func(t *testing.T) {
			assertGoldenFixture(t, file, func() any { return new(PermissionAuditPageV1) })
			var p PermissionAuditPageV1
			decodeFixture(t, file, &p)
			if err := p.Validate(); err != nil {
				t.Errorf("Validate = %v", err)
			}
		})
	}
}

// An empty page is sent as [], never null, and a page with no more after it
// carries no next_before.
func TestPermissionAuditPageWire(t *testing.T) {
	b, err := json.Marshal(PermissionAuditPageV1{Category: PermissionAuditAll, Events: []AuditEventV1{}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), `{"category":"all","events":[]}`; got != want {
		t.Errorf("wire = %s, want %s", got, want)
	}
}

func TestPermissionAuditCategoryValid(t *testing.T) {
	for _, c := range Vocabularies["PermissionAuditCategory"] {
		if !PermissionAuditCategory(c).Valid() {
			t.Errorf("%q is listed but not Valid", c)
		}
	}
	for _, c := range []string{"", "All", "audit", "temporary_room", "member-links"} {
		if PermissionAuditCategory(c).Valid() {
			t.Errorf("%q is Valid", c)
		}
	}
}

func TestPermissionAuditPageValidate(t *testing.T) {
	at := NewTimestamp(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	ev := func(id int64) AuditEventV1 {
		return AuditEventV1{Schema: AuditEventSchemaV1, ID: id, Actor: "system", Action: "permissions_changed", CreatedAt: at}
	}
	ok := func() PermissionAuditPageV1 {
		return PermissionAuditPageV1{
			Category: PermissionAuditPermissions, Events: []AuditEventV1{ev(9), ev(5)}, NextBefore: 5,
			Activity: &PermissionAuditActivityV1{MemberChannelsCreated7d: 2},
		}
	}
	tests := []struct {
		name    string
		mutate  func(*PermissionAuditPageV1)
		wantErr string
	}{
		{"valid", func(*PermissionAuditPageV1) {}, ""},
		{"empty page", func(p *PermissionAuditPageV1) { p.Events, p.NextBefore = []AuditEventV1{}, 0 }, ""},
		{"no activity", func(p *PermissionAuditPageV1) { p.Activity = nil }, ""},
		{"an unknown category is kept", func(p *PermissionAuditPageV1) { p.Category = "rooms_later" }, ""},
		{"no category", func(p *PermissionAuditPageV1) { p.Category = "" }, "category"},
		{"negative cursor", func(p *PermissionAuditPageV1) { p.NextBefore = -1 }, "next_before"},
		{"cursor above the last event", func(p *PermissionAuditPageV1) { p.NextBefore = 6 }, "next_before"},
		{"oldest first", func(p *PermissionAuditPageV1) { p.Events = []AuditEventV1{ev(5), ev(9)} }, "newest first"},
		{"an id twice", func(p *PermissionAuditPageV1) { p.Events = []AuditEventV1{ev(5), ev(5)}; p.NextBefore = 0 }, "newest first"},
		{"an invalid event", func(p *PermissionAuditPageV1) { p.Events[1].Action = "" }, "event 1"},
		{"rooms open", func(p *PermissionAuditPageV1) { p.Activity.TemporaryRoomsOpen = new(int64(0)) }, ""},
		{"fewer than no rooms open", func(p *PermissionAuditPageV1) { p.Activity.TemporaryRoomsOpen = new(int64(-1)) }, "temporary_rooms_open"},
		{"negative count", func(p *PermissionAuditPageV1) { p.Activity.MemberChannelsCreated7d = -1 }, "member_channels_created_7d"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := ok()
			tt.mutate(&p)
			err := p.Validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("Validate = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("Validate = %v, want an error naming %q", err, tt.wantErr)
			}
		})
	}
}
