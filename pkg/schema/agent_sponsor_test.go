package schema

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The wire shapes of Permissions V2 B5 (issue #3146,
// docs/design/permissions-v2/03-design.md §5.0, §5.3 and
// 04-multi-community.md §7.1): sponsors, membership provenance, suspended
// grants and dual-identity audit. All additive, so no published fixture
// changes and no version moves. Nothing fills the new fields yet; the later
// B5 issues do.

func TestAgentSponsorGoldenFixtures(t *testing.T) {
	for _, tt := range []struct {
		file string
		new  func() any
	}{
		// Membership provenance, as a viewer who is shown Role sees it. The
		// five values are all here: invite, operator_standing, added and
		// break_glass on a row each, self_join in the members document.
		{"channel-member-v1-via.json", func() any { return new(ChannelMemberV1) }},
		{"channel-member-v1-via-operator-standing.json", func() any { return new(ChannelMemberV1) }},
		{"channel-member-v1-via-agent.json", func() any { return new(ChannelMemberV1) }},
		{"channel-member-v1-via-break-glass.json", func() any { return new(ChannelMemberV1) }},
		{"channel-members-v1-via.json", func() any { return new(ChannelMembersV1) }},
		// The sponsor on an agent's admin record, and the owner's
		// reassignment body.
		{"principal-admin-v1-agent-sponsor.json", func() any { return new(PrincipalAdminV1) }},
		{"put-agent-sponsor-request-v1.json", func() any { return new(PutAgentSponsorRequestV1) }},
		// A suspended grant in each form and with each reason, and the two
		// manifest answers that list them.
		{"suspended-grant-v1.json", func() any { return new(SuspendedGrantV1) }},
		{"suspended-grant-v1-capability.json", func() any { return new(SuspendedGrantV1) }},
		{"suspended-grant-v1-operator-standing.json", func() any { return new(SuspendedGrantV1) }},
		{"get-agent-manifest-response-v1-suspended.json", func() any { return new(GetAgentManifestResponseV1) }},
		{"put-agent-manifest-response-v1-suspended.json", func() any { return new(PutAgentManifestResponseV1) }},
		// Dual-identity audit: an agent's act and an agent's refusal, each
		// naming the sponsor; then a row for each new action, none of which
		// is an agent's act. The detail of each is an example: detail is
		// free text the trail keeps as written.
		{"audit-event-v1-sponsor.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-access-denied-sponsor-ceiling.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-sponsor-set.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-sponsor-reassigned.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-sponsors-backfilled.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-paused-sponsor-lost.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-grant-suspended.json", func() any { return new(AuditEventV1) }},
		{"audit-event-v1-agent-grant-restored.json", func() any { return new(AuditEventV1) }},
		// The two notices and the two refusals.
		{"account-notice-v1-agent-paused.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-agent-grants-over-ceiling.json", func() any { return new(AccountNoticeV1) }},
		{"error-sponsor-not-eligible.json", func() any { return new(Error) }},
		{"error-delegation-exceeds-sponsor.json", func() any { return new(Error) }},
	} {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

// The fixtures are valid documents, carrying the values they exist to show.
func TestAgentSponsorFixturesValidate(t *testing.T) {
	t.Run("member rows", func(t *testing.T) {
		for file, want := range map[string]ChannelMembershipVia{
			"channel-member-v1-via.json":                   ChannelMembershipViaInvite,
			"channel-member-v1-via-operator-standing.json": ChannelMembershipViaOperatorStanding,
			"channel-member-v1-via-agent.json":             ChannelMembershipViaAdded,
			"channel-member-v1-via-break-glass.json":       ChannelMembershipViaBreakGlass,
		} {
			var m ChannelMemberV1
			readFixture(t, file, &m)
			if m.Via != want {
				t.Errorf("%s: via = %q, want %q", file, m.Via, want)
			}
			if err := m.Validate(); err != nil {
				t.Errorf("%s: Validate() = %v, want nil", file, err)
			}
		}
		// An agent's row carries no role, and carries via all the same.
		var agent ChannelMemberV1
		readFixture(t, "channel-member-v1-via-agent.json", &agent)
		if agent.Kind != PrincipalAgent || agent.Role != "" {
			t.Errorf("agent row: kind %q role %q, want an agent with no role", agent.Kind, agent.Role)
		}
	})
	t.Run("members document", func(t *testing.T) {
		var d ChannelMembersV1
		readFixture(t, "channel-members-v1-via.json", &d)
		if err := d.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
		var got []string
		for _, m := range d.Members {
			if !m.Via.Valid() {
				t.Errorf("member %d: via %q is not in the vocabulary", m.PrincipalID, m.Via)
			}
			got = append(got, string(m.Via))
		}
		// What a single-community server writes: every value but break_glass.
		slices.Sort(got)
		if want := []string{"added", "added", "invite", "operator_standing", "self_join"}; !reflect.DeepEqual(got, want) {
			t.Errorf("via values = %v, want %v", got, want)
		}
	})
	t.Run("admin record", func(t *testing.T) {
		var p PrincipalAdminV1
		readFixture(t, "principal-admin-v1-agent-sponsor.json", &p)
		if p.Kind != PrincipalAgent || p.SponsorID == nil || *p.SponsorID != 2 {
			t.Errorf("kind %q sponsor_id %v, want an agent sponsored by 2", p.Kind, p.SponsorID)
		}
	})
	t.Run("reassignment", func(t *testing.T) {
		var r PutAgentSponsorRequestV1
		readFixture(t, "put-agent-sponsor-request-v1.json", &r)
		if err := r.Validate(); err != nil {
			t.Errorf("Validate() = %v, want nil", err)
		}
	})
	t.Run("suspended grants", func(t *testing.T) {
		seen := map[SuspendedGrantReason]bool{}
		for _, file := range []string{"suspended-grant-v1.json", "suspended-grant-v1-capability.json", "suspended-grant-v1-operator-standing.json"} {
			var g SuspendedGrantV1
			readFixture(t, file, &g)
			if err := g.Validate(); err != nil {
				t.Errorf("%s: Validate() = %v, want nil", file, err)
			}
			seen[g.Reason] = true
		}
		for _, reason := range Vocabularies["SuspendedGrantReason"] {
			if !seen[SuspendedGrantReason(reason)] {
				t.Errorf("no suspended-grant fixture shows the reason %q", reason)
			}
		}
	})
	t.Run("manifest answers", func(t *testing.T) {
		var get GetAgentManifestResponseV1
		readFixture(t, "get-agent-manifest-response-v1-suspended.json", &get)
		var put PutAgentManifestResponseV1
		readFixture(t, "put-agent-manifest-response-v1-suspended.json", &put)
		for name, answer := range map[string]struct {
			manifest  AgentManifestV1
			suspended []SuspendedGrantV1
		}{
			"get": {get.Manifest, get.Suspended},
			"put": {put.Manifest, put.Suspended},
		} {
			if err := answer.manifest.Validate(); err != nil {
				t.Errorf("%s: manifest: %v", name, err)
			}
			if len(answer.suspended) == 0 {
				t.Errorf("%s: no suspended grant", name)
			}
			// A suspended grant is one the manifest still lists.
			for _, g := range answer.suspended {
				if err := g.Validate(); err != nil {
					t.Errorf("%s: %v", name, err)
				}
				if g.Capability != "" && !answer.manifest.Allows(g.Capability) {
					t.Errorf("%s: suspends capability %q, which the manifest does not grant", name, g.Capability)
				}
				if g.ChannelID != 0 && !answer.manifest.AllowsChannel(g.ChannelID, g.ChannelPermission) {
					t.Errorf("%s: suspends %q in channel %d, which the manifest does not grant", name, g.ChannelPermission, g.ChannelID)
				}
			}
		}
		// Suspension is per grant: the get fixture's agent keeps read in 7.
		if !get.Manifest.AllowsChannel(7, ChannelPermissionRead) || slices.ContainsFunc(get.Suspended, func(g SuspendedGrantV1) bool {
			return g.ChannelID == 7 && g.ChannelPermission == ChannelPermissionRead
		}) {
			t.Error("get: read in channel 7 should be granted and not suspended")
		}
	})
	t.Run("audit rows", func(t *testing.T) {
		for file, want := range map[string]struct{ action, sponsor string }{
			"audit-event-v1-sponsor.json":                       {"approval_created", "principal:2"},
			"audit-event-v1-access-denied-sponsor-ceiling.json": {"access_denied", "principal:2"},
			"audit-event-v1-agent-sponsor-set.json":             {AuditActionAgentSponsorSet, ""},
			"audit-event-v1-agent-sponsor-reassigned.json":      {AuditActionAgentSponsorReassigned, ""},
			"audit-event-v1-agent-sponsors-backfilled.json":     {AuditActionAgentSponsorsBackfilled, ""},
			"audit-event-v1-agent-paused-sponsor-lost.json":     {AuditActionAgentPausedSponsorLost, ""},
			"audit-event-v1-agent-grant-suspended.json":         {AuditActionAgentGrantSuspended, ""},
			"audit-event-v1-agent-grant-restored.json":          {AuditActionAgentGrantRestored, ""},
		} {
			var e AuditEventV1
			readFixture(t, file, &e)
			if err := e.Validate(); err != nil {
				t.Errorf("%s: Validate() = %v, want nil", file, err)
			}
			if e.Action != want.action || e.Sponsor != want.sponsor {
				t.Errorf("%s: action %q sponsor %q, want %q and %q", file, e.Action, e.Sponsor, want.action, want.sponsor)
			}
		}
		var denied AuditEventV1
		readFixture(t, "audit-event-v1-access-denied-sponsor-ceiling.json", &denied)
		if !strings.HasSuffix(denied.Detail, " reason="+AccessDeniedReasonSponsorCeiling) {
			t.Errorf("detail = %q, want it to end with the reason %q", denied.Detail, AccessDeniedReasonSponsorCeiling)
		}
	})
	t.Run("notices", func(t *testing.T) {
		for file, want := range map[string]AccountNoticeKind{
			"account-notice-v1-agent-paused.json":              AccountNoticeKindAgentPausedSponsorLost,
			"account-notice-v1-agent-grants-over-ceiling.json": AccountNoticeKindAgentGrantsOverCeiling,
		} {
			var n AccountNoticeV1
			readFixture(t, file, &n)
			if err := n.Validate(); err != nil {
				t.Errorf("%s: Validate() = %v, want nil", file, err)
			}
			// The agent notices name nobody.
			if n.Kind != want || n.ByName != "" || n.DeviceName != "" {
				t.Errorf("%s: kind %q by_name %q device_name %q, want %q naming nobody", file, n.Kind, n.ByName, n.DeviceName, want)
			}
		}
	})
	t.Run("errors", func(t *testing.T) {
		for file, want := range map[string]string{
			"error-sponsor-not-eligible.json":       ErrorCodeSponsorNotEligible,
			"error-delegation-exceeds-sponsor.json": ErrorCodeDelegationExceedsSponsor,
		} {
			var e Error
			readFixture(t, file, &e)
			if e.Code != want || e.Message == "" {
				t.Errorf("%s: code %q message %q, want code %q and a message", file, e.Code, e.Message, want)
			}
		}
	})
}

// Every new field is optional: a document written before it decodes with the
// field at its zero value, and encodes again without it. The fixtures here
// are published ones, which carry none of the new fields.
func TestAgentSponsorFieldsAbsent(t *testing.T) {
	t.Run("channel member", func(t *testing.T) {
		var m ChannelMemberV1
		decodeFixture(t, "channel-member-v1-manager.json", &m)
		if m.Via != "" {
			t.Errorf("via = %q, want empty", m.Via)
		}
		assertNoKey(t, m, "via")
	})
	t.Run("admin record", func(t *testing.T) {
		var p PrincipalAdminV1
		decodeFixture(t, "principal-admin-v1.json", &p)
		if p.SponsorID != nil {
			t.Errorf("sponsor_id = %d, want absent", *p.SponsorID)
		}
		assertNoKey(t, p, "sponsor_id")
	})
	t.Run("manifest answers", func(t *testing.T) {
		var get GetAgentManifestResponseV1
		decodeFixture(t, "get-agent-manifest-response-v1.json", &get)
		var put PutAgentManifestResponseV1
		decodeFixture(t, "put-agent-manifest-response-v1.json", &put)
		if get.Suspended != nil || put.Suspended != nil {
			t.Errorf("suspended = %v and %v, want both absent", get.Suspended, put.Suspended)
		}
		assertNoKey(t, get, "suspended")
		assertNoKey(t, put, "suspended")
		// "Absent when none": an empty list is left out too, not sent as [].
		get.Suspended = []SuspendedGrantV1{}
		assertNoKey(t, get, "suspended")
	})
	t.Run("audit event", func(t *testing.T) {
		var e AuditEventV1
		decodeFixture(t, "audit-event-v1.json", &e)
		if e.Sponsor != "" {
			t.Errorf("sponsor = %q, want empty", e.Sponsor)
		}
		assertNoKey(t, e, "sponsor")
	})
}

// assertNoKey fails when v's JSON object has the key.
func assertNoKey(t *testing.T, v any, key string) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc[key]; ok {
		t.Errorf("%T encodes %q when it is unset: %s", v, key, raw)
	}
}

// The provenance vocabulary is exactly the five values, break_glass among
// them from this first version (04-multi-community.md §7.1), and the server
// side refuses anything else.
func TestChannelMembershipVia(t *testing.T) {
	want := []string{"invite", "self_join", "added", "operator_standing", "break_glass"}
	if got := Vocabularies["ChannelMembershipVia"]; !reflect.DeepEqual(got, want) {
		t.Errorf("Vocabularies[ChannelMembershipVia] = %q, want %q", got, want)
	}
	for _, tt := range []struct {
		via             ChannelMembershipVia
		valid, ordinary bool
	}{
		{ChannelMembershipViaInvite, true, true},
		{ChannelMembershipViaSelfJoin, true, true},
		{ChannelMembershipViaAdded, true, true},
		// The two that never count toward an agent's grant ceiling.
		{ChannelMembershipViaOperatorStanding, true, false},
		{ChannelMembershipViaBreakGlass, true, false},
		// Not in the vocabulary, and so not ordinary either: the ceiling
		// names the paths that count.
		{"", false, false},
		{"Invite", false, false},
		{"self-join", false, false},
		{"selfjoin", false, false},
		{" added", false, false},
		{"operator", false, false},
		{"break-glass", false, false},
		{"creator", false, false},
		{"migration", false, false},
		{"*", false, false},
	} {
		if got := tt.via.Valid(); got != tt.valid {
			t.Errorf("ChannelMembershipVia(%q).Valid() = %v, want %v", tt.via, got, tt.valid)
		}
		if got := tt.via.Ordinary(); got != tt.ordinary {
			t.Errorf("ChannelMembershipVia(%q).Ordinary() = %v, want %v", tt.via, got, tt.ordinary)
		}
	}
	// Every ordinary path is a value of the vocabulary, and exactly three are.
	ordinary := 0
	for _, v := range want {
		if ChannelMembershipVia(v).Ordinary() {
			ordinary++
		}
	}
	if ordinary != 3 {
		t.Errorf("%d values are ordinary paths, want 3", ordinary)
	}
}

// The vocabulary is client-tolerant: a members document a client validates as
// it arrives keeps a via it does not know. The server's own check is Valid.
func TestChannelMembersKeepUnknownVia(t *testing.T) {
	d := fixtureChannelMembers()
	d.Members[0].Via = "a_later_path"
	if err := d.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil: a client does not refuse a via it does not know", err)
	}
	if d.Members[0].Via.Valid() {
		t.Error(`ChannelMembershipVia("a_later_path").Valid() = true, want false`)
	}
	// Unlike role, an agent's row may carry it.
	d.Members[1].Via = ChannelMembershipViaAdded
	if err := d.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil: an agent's membership has a provenance", err)
	}
}

func TestSuspendedGrantReason(t *testing.T) {
	want := []string{"sponsor_lacks_permission", "sponsor_not_member", "sponsor_membership_by_operator_standing"}
	if got := Vocabularies["SuspendedGrantReason"]; !reflect.DeepEqual(got, want) {
		t.Errorf("Vocabularies[SuspendedGrantReason] = %q, want %q", got, want)
	}
	for _, r := range want {
		if !SuspendedGrantReason(r).Valid() {
			t.Errorf("SuspendedGrantReason(%q).Valid() = false, want true", r)
		}
	}
	for _, r := range []SuspendedGrantReason{"", "sponsor_ceiling", "sponsor_lost", "sponsor_not_eligible", "Sponsor_Not_Member", "sponsor-not-member", "sponsor_membership_by_break_glass", "*"} {
		if r.Valid() {
			t.Errorf("SuspendedGrantReason(%q).Valid() = true, want false", r)
		}
	}
}

func TestSuspendedGrantValidate(t *testing.T) {
	tests := []struct {
		name    string
		grant   SuspendedGrantV1
		wantErr string
	}{
		{name: "a capability", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, Reason: SuspendedGrantSponsorLacksPermission}},
		{name: "a channel grant, sponsor not a member", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorNotMember}},
		{name: "a channel grant, operator standing", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionRead, Reason: SuspendedGrantSponsorMembershipByOperatorStanding}},
		{name: "a channel grant, sponsor may not do it there", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionAttach, Reason: SuspendedGrantSponsorLacksPermission}},

		{name: "nothing named", grant: SuspendedGrantV1{Reason: SuspendedGrantSponsorNotMember}, wantErr: "names nothing"},
		{name: "both forms", grant: SuspendedGrantV1{Capability: CapabilityMessagesPost, ChannelID: 7, ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorNotMember}, wantErr: "an entry names one grant"},
		{name: "a capability and a channel", grant: SuspendedGrantV1{Capability: CapabilityMessagesPost, ChannelID: 7, Reason: SuspendedGrantSponsorNotMember}, wantErr: "an entry names one grant"},
		{name: "unknown capability", grant: SuspendedGrantV1{Capability: "messages.delete", Reason: SuspendedGrantSponsorLacksPermission}, wantErr: `capability "messages.delete"`},
		{name: "a channel with no permission", grant: SuspendedGrantV1{ChannelID: 7, Reason: SuspendedGrantSponsorNotMember}, wantErr: "names no channel_permission"},
		{name: "a permission with no channel", grant: SuspendedGrantV1{ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorNotMember}, wantErr: "channel_id must be positive"},
		{name: "negative channel", grant: SuspendedGrantV1{ChannelID: -7, ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorNotMember}, wantErr: "channel_id must be positive"},
		{name: "unknown channel permission", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: "moderate", Reason: SuspendedGrantSponsorNotMember}, wantErr: `channel_permission "moderate"`},
		// An operator permission is not a channel permission: the entry does
		// not name a manifest's Permissions.
		{name: "an operator permission as a channel permission", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermission(PermManageMembers), Reason: SuspendedGrantSponsorLacksPermission}, wantErr: `channel_permission "manage_members"`},
		{name: "no reason", grant: SuspendedGrantV1{Capability: CapabilityAdminAct}, wantErr: `reason ""`},
		{name: "unknown reason", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, Reason: "sponsor_lost"}, wantErr: `reason "sponsor_lost"`},
		// A membership reason is about a channel.
		{name: "a capability, sponsor not a member", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, Reason: SuspendedGrantSponsorNotMember}, wantErr: "is about a channel"},
		{name: "a capability, operator standing", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, Reason: SuspendedGrantSponsorMembershipByOperatorStanding}, wantErr: "is about a channel"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.grant.Validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("Validate() = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("Validate() = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

// A reader keeps an entry it cannot place, and a reason it does not know: a
// later server may suspend a kind of grant this version has no field for.
// Validate is the producer's check; a reader does not call it.
func TestSuspendedGrantReaderTolerance(t *testing.T) {
	raw := `{"manifest":{"schema":"conch.agent_manifest.v1","principal_id":9,"display_name":"builder","tier":"A","created_at":"2026-12-19T12:00:00.000Z","updated_at":"2026-12-19T12:00:00.000Z"},` +
		`"suspended":[{"a_later_kind":"x","reason":"a_later_reason"}]}`
	var get GetAgentManifestResponseV1
	if err := json.Unmarshal([]byte(raw), &get); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(get.Suspended) != 1 || get.Suspended[0].Reason != "a_later_reason" {
		t.Fatalf("suspended = %+v, want the one entry with its reason kept", get.Suspended)
	}
	if get.Suspended[0].Capability != "" || get.Suspended[0].ChannelID != 0 {
		t.Errorf("entry = %+v, want neither form", get.Suspended[0])
	}
}

func TestPutAgentSponsorRequestValidate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"a sponsor", `{"sponsor_id":2}`, false},
		// No body clears a sponsor: an agent always has one.
		{"empty", `{}`, true},
		{"zero", `{"sponsor_id":0}`, true},
		{"null", `{"sponsor_id":null}`, true},
		{"negative", `{"sponsor_id":-2}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var r PutAgentSponsorRequestV1
			if err := json.Unmarshal([]byte(tt.raw), &r); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if err := r.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
	// The body names an id and nothing else: no name to resolve, and no
	// field by which a caller could say who it is acting for.
	typ := reflect.TypeOf(PutAgentSponsorRequestV1{})
	if typ.NumField() != 1 || typ.Field(0).Tag.Get("json") != "sponsor_id" {
		t.Errorf("PutAgentSponsorRequestV1 has %d fields, want sponsor_id alone", typ.NumField())
	}
}

// The sponsor of an audit row is "principal:<id>", the form its actor has,
// and nothing looser. Its absence is always valid.
func TestAuditEventSponsorValidate(t *testing.T) {
	base := AuditEventV1{
		Schema: AuditEventSchemaV1, ID: 61, Actor: "principal:9", Action: "approval_created",
		Subject: "approval:14", CreatedAt: NewTimestamp(time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)),
	}
	for _, tt := range []struct {
		sponsor string
		wantErr bool
	}{
		{"", false},
		{"principal:2", false},
		{"principal:9223372036854775807", false},
		{"principal:9223372036854775808", true},
		{"principal:0", true},
		{"principal:02", true},
		{"principal:-2", true},
		{"principal:+2", true},
		{"principal:", true},
		{"principal:2 ", true},
		{" principal:2", true},
		{"principal:2,principal:3", true},
		{"principal:two", true},
		{"principal:2.0", true},
		{"Principal:2", true},
		{"2", true},
		{"nick", true},
		{"system", true},
		{"account:2", true},
		{"hook:2", true},
	} {
		e := base
		e.Sponsor = tt.sponsor
		if err := e.Validate(); (err != nil) != tt.wantErr {
			t.Errorf("sponsor %q: Validate() = %v, wantErr %v", tt.sponsor, err, tt.wantErr)
		}
	}
}

// The export puts one object on each line. A row with a sponsor is the
// published line with the sponsor after it: the seven keys every row has keep
// their order, and a row without one is byte for byte what it was
// (TestAuditEventWireLine).
func TestAuditEventSponsorWireLine(t *testing.T) {
	e := AuditEventV1{
		Schema: AuditEventSchemaV1, ID: 42, Actor: "principal:9", Action: "approval_created",
		Subject: "approval:7", Detail: "x",
		CreatedAt: NewTimestamp(time.Date(2026, 10, 12, 18, 0, 0, 0, time.UTC)),
		Sponsor:   "principal:3",
	}
	got, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"schema":"conch.audit_event.v1","id":42,"actor":"principal:9","action":"approval_created","subject":"approval:7","detail":"x","created_at":"2026-10-12T18:00:00.000Z","sponsor":"principal:3"}`
	if string(got) != want {
		t.Errorf("line = %s\nwant   %s", got, want)
	}
}

// The new codes, actions, reason and kinds are spelled as the issue names
// them, and the notice vocabulary grew at its end.
func TestAgentSponsorNames(t *testing.T) {
	// A list, not a map: the pause's audit action and its notice share a name.
	for _, name := range []struct{ got, want string }{
		{ErrorCodeSponsorNotEligible, "sponsor_not_eligible"},
		{ErrorCodeDelegationExceedsSponsor, "delegation_exceeds_sponsor"},
		{AuditActionAgentSponsorSet, "agent_sponsor_set"},
		{AuditActionAgentSponsorReassigned, "agent_sponsor_reassigned"},
		{AuditActionAgentSponsorsBackfilled, "agent_sponsors_backfilled"},
		{AuditActionAgentPausedSponsorLost, "agent_paused_sponsor_lost"},
		{AuditActionAgentGrantSuspended, "agent_grant_suspended"},
		{AuditActionAgentGrantRestored, "agent_grant_restored"},
		{AccessDeniedReasonSponsorCeiling, "sponsor_ceiling"},
		{string(AccountNoticeKindAgentPausedSponsorLost), "agent_paused_sponsor_lost"},
		{string(AccountNoticeKindAgentGrantsOverCeiling), "agent_grants_over_ceiling"},
		{string(SuspendedGrantSponsorLacksPermission), "sponsor_lacks_permission"},
		{string(SuspendedGrantSponsorNotMember), "sponsor_not_member"},
		{string(SuspendedGrantSponsorMembershipByOperatorStanding), "sponsor_membership_by_operator_standing"},
	} {
		if name.got != name.want {
			t.Errorf("name %q, want %q", name.got, name.want)
		}
	}
	want := []string{
		"password_set_by_link", "operator_sign_in_kept", "recovery_requested", "password_reset_with_recovery_code",
		"agent_paused_sponsor_lost", "agent_grants_over_ceiling",
	}
	if got := Vocabularies["AccountNoticeKind"]; !reflect.DeepEqual(got, want) {
		t.Errorf("Vocabularies[AccountNoticeKind] = %q, want %q", got, want)
	}
	for _, k := range []AccountNoticeKind{AccountNoticeKindAgentPausedSponsorLost, AccountNoticeKindAgentGrantsOverCeiling} {
		if !k.Valid() {
			t.Errorf("AccountNoticeKind(%q).Valid() = false, want true", k)
		}
	}
	for _, k := range []AccountNoticeKind{"agent_paused", "agent_grant_suspended", "sponsor_lost", "agent_grants_over_ceiling "} {
		if k.Valid() {
			t.Errorf("AccountNoticeKind(%q).Valid() = true, want false", k)
		}
	}
	// The three are client-tolerant, as their contracts say.
	for _, name := range []string{"ChannelMembershipVia", "SuspendedGrantReason", "AccountNoticeKind"} {
		if TSVocabularyModes[name] != TSTolerant {
			t.Errorf("TSVocabularyModes[%q] is strict; the type's contract says a client shows a value it does not know by its name", name)
		}
	}
}

// The authority facts ride only on the shapes documented to carry them: via
// on a channel member's row, sponsor_id on the operator's record of a
// principal and in the owner's reassignment body, suspended on the two
// manifest answers. No shape a plain member reads (whoami, the member
// directory, a message's author) gained one.
func TestAgentSponsorFieldsOnlyWhereDocumented(t *testing.T) {
	allowed := map[string][]string{
		"via":        {"ChannelMemberV1"},
		"sponsor_id": {"PrincipalAdminV1", "PutAgentSponsorRequestV1"},
		"sponsor":    {"AuditEventV1"},
		"suspended":  {"GetAgentManifestResponseV1", "PutAgentManifestResponseV1"},
	}
	types := []reflect.Type{reflect.TypeOf(AuditEventV1{}), reflect.TypeOf(PutAgentManifestResponseV1{})}
	for _, row := range TSTypes {
		types = append(types, reflect.TypeOf(row.Value))
	}
	for _, u := range TSUnions {
		types = append(types, reflect.TypeOf(u.Value))
	}
	found := map[string][]string{}
	seen := map[reflect.Type]bool{}
	for _, typ := range types {
		if seen[typ] {
			continue
		}
		seen[typ] = true
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if _, watched := allowed[name]; watched {
				found[name] = append(found[name], typ.Name())
			}
		}
	}
	for name, want := range allowed {
		got := found[name]
		slices.Sort(got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q is a field of %v, want exactly %v", name, got, want)
		}
	}
}
