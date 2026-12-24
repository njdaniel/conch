package schema

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestPermissionWhyGoldenFixtures(t *testing.T) {
	for _, file := range []string{
		// A member allowed to post: membership, then the posting rule.
		"permission-why-response-v1.json",
		// A braked member and a catalog permission with a requirement.
		"permission-why-response-v1-permission.json",
		// An agent whose grant the sponsor's ceiling suspends.
		"permission-why-response-v1-agent.json",
		// An owner.
		"permission-why-response-v1-owner.json",
	} {
		t.Run(file, func(t *testing.T) {
			assertGoldenFixture(t, file, func() any { return new(PermissionWhyResponseV1) })
			var r PermissionWhyResponseV1
			decodeFixture(t, file, &r)
			if err := r.Validate(); err != nil {
				t.Errorf("Validate = %v", err)
			}
		})
	}
}

// The first actions are the catalog, in its order and spelled as its
// permissions; the rest are the channel acts, none of which is a catalog
// permission.
func TestPermissionWhyActionsAreTheCatalog(t *testing.T) {
	actions := PermissionWhyActions()
	if len(actions) != len(Permissions)+8 {
		t.Fatalf("%d actions, want the %d catalog permissions and 8 channel acts", len(actions), len(Permissions))
	}
	for i, p := range Permissions {
		if string(actions[i]) != string(p) {
			t.Errorf("action %d = %q, want the catalog's %q", i, actions[i], p)
		}
		if actions[i].ChannelAct() {
			t.Errorf("%q is a catalog permission, not a channel act", actions[i])
		}
	}
	for _, a := range actions[len(Permissions):] {
		if !a.ChannelAct() || Permission(a).Valid() {
			t.Errorf("%q should be a channel act and not a permission", a)
		}
	}
}

// There is no DM or call action (ADR-017 D3, D10; 03 §7 item 5): no action
// names either, and the likely spellings of one are not Valid.
func TestPermissionWhyHasNoDMOrCallAction(t *testing.T) {
	for _, a := range PermissionWhyActions() {
		for _, word := range strings.Split(string(a), "_") {
			if slices.Contains([]string{"dm", "dms", "call", "calls", "direct"}, word) {
				t.Errorf("action %q names a DM or a call", a)
			}
		}
	}
	for _, a := range []string{"send_dm", "dm", "start_call", "call", "join_call", "accept_call", "message_directly", "read_dms"} {
		if PermissionWhyAction(a).Valid() {
			t.Errorf("%q is Valid", a)
		}
	}
}

func TestPermissionWhyWire(t *testing.T) {
	b, err := json.Marshal(PermissionWhyResponseV1{Action: PermissionWhyUseVoice, Principal: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), `{"allowed":false,"action":"use_voice","principal":2,"chain":[]}`; got != want {
		t.Errorf("wire = %s, want %s", got, want)
	}
}

func TestPermissionWhyValidate(t *testing.T) {
	link := func(k PermissionWhyLinkKind, holds bool) PermissionWhyLinkV1 {
		return PermissionWhyLinkV1{Kind: k, Holds: holds, Detail: "because"}
	}
	ok := func() PermissionWhyResponseV1 {
		return PermissionWhyResponseV1{
			Allowed: true, Action: PermissionWhyPost, Principal: 4, Channel: 2,
			Chain: []PermissionWhyLinkV1{link(PermissionWhyLinkChannelMembership, true), link(PermissionWhyLinkPostingRule, true)},
		}
	}
	tests := []struct {
		name   string
		edit   func(*PermissionWhyResponseV1)
		errHas string
	}{
		{"valid", func(*PermissionWhyResponseV1) {}, ""},
		{"denied by one link", func(r *PermissionWhyResponseV1) { r.Allowed = false; r.Chain[1].Holds = false }, ""},
		{"catalog permission without a channel", func(r *PermissionWhyResponseV1) { r.Action = PermissionWhyUseVoice; r.Channel = 0 }, ""},
		{"a later action, a later kind", func(r *PermissionWhyResponseV1) {
			r.Action, r.Channel, r.Chain[0].Kind = "a_later_action", 0, "a_later_kind"
		}, ""},
		{"no action", func(r *PermissionWhyResponseV1) { r.Action = "" }, "no action"},
		{"no principal", func(r *PermissionWhyResponseV1) { r.Principal = 0 }, "principal"},
		{"negative channel", func(r *PermissionWhyResponseV1) { r.Channel = -1 }, "negative"},
		{"channel act without a channel", func(r *PermissionWhyResponseV1) { r.Channel = 0 }, "do not agree"},
		{"catalog permission with a channel", func(r *PermissionWhyResponseV1) { r.Action = PermissionWhyUseVoice }, "do not agree"},
		{"empty chain", func(r *PermissionWhyResponseV1) { r.Chain = nil }, "empty chain"},
		{"link without a kind", func(r *PermissionWhyResponseV1) { r.Chain[0].Kind = "" }, "no kind"},
		{"link without a detail", func(r *PermissionWhyResponseV1) { r.Chain[0].Detail = "" }, "no detail"},
		{"allowed with a failing link", func(r *PermissionWhyResponseV1) { r.Chain[1].Holds = false }, "chain says"},
		{"refused with every link holding", func(r *PermissionWhyResponseV1) { r.Allowed = false }, "chain says"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := ok()
			tt.edit(&r)
			err := r.Validate()
			switch {
			case tt.errHas == "" && err != nil:
				t.Errorf("Validate = %v, want nil", err)
			case tt.errHas != "" && (err == nil || !strings.Contains(err.Error(), tt.errHas)):
				t.Errorf("Validate = %v, want an error containing %q", err, tt.errHas)
			}
		})
	}
}

func TestPermissionWhyLinkKindValid(t *testing.T) {
	kinds := Vocabularies["PermissionWhyLinkKind"]
	for _, k := range kinds {
		if !PermissionWhyLinkKind(k).Valid() {
			t.Errorf("%q is listed but not Valid", k)
		}
	}
	// D-B7-2's list, exactly.
	want := []string{"role_cell", "owner", "brake", "channel_membership", "posting_rule", "manager_standing",
		"room_owner_standing", "manifest_grant", "sponsor_ceiling", "suspended_grant"}
	if !slices.Equal(kinds, want) {
		t.Errorf("link kinds = %q, want %q", kinds, want)
	}
}
