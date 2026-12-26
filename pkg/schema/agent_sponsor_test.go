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
		{"channel-member-v1-via-operator-standing-added-by-operator.json", func() any { return new(ChannelMemberV1) }},
		{"channel-member-v1-via-agent.json", func() any { return new(ChannelMemberV1) }},
		{"channel-member-v1-via-break-glass.json", func() any { return new(ChannelMemberV1) }},
		{"channel-members-v1-via.json", func() any { return new(ChannelMembersV1) }},
		// The sponsor on an agent's admin record, and the owner's
		// reassignment body with its answer.
		{"principal-admin-v1-agent-sponsor.json", func() any { return new(PrincipalAdminV1) }},
		{"put-agent-sponsor-request-v1.json", func() any { return new(PutAgentSponsorRequestV1) }},
		{"put-agent-sponsor-response-v1.json", func() any { return new(PutAgentSponsorResponseV1) }},
		// A suspended grant in each of its three forms and with each reason,
		// and the manifest answers that list them: channel grants on both
		// answers, and a permission of an AI administrator's manifest.
		{"suspended-grant-v1.json", func() any { return new(SuspendedGrantV1) }},
		{"suspended-grant-v1-capability.json", func() any { return new(SuspendedGrantV1) }},
		{"suspended-grant-v1-operator-standing.json", func() any { return new(SuspendedGrantV1) }},
		{"suspended-grant-v1-permission.json", func() any { return new(SuspendedGrantV1) }},
		// The voice reasons (issue #3240): use_voice on voice.join, and the
		// camera and the screen share on a channel's voice_talk.
		{"suspended-grant-v1-sponsor-lacks-use-voice.json", func() any { return new(SuspendedGrantV1) }},
		{"suspended-grant-v1-sponsor-lacks-use-camera.json", func() any { return new(SuspendedGrantV1) }},
		{"suspended-grant-v1-sponsor-lacks-share-screen.json", func() any { return new(SuspendedGrantV1) }},
		{"get-agent-manifest-response-v1-suspended.json", func() any { return new(GetAgentManifestResponseV1) }},
		{"get-agent-manifest-response-v1-suspended-permission.json", func() any { return new(GetAgentManifestResponseV1) }},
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
		// The two notices, each as the server writes it, naming its agent,
		// and each with no name, which a client still shows; then the two
		// refusals.
		{"account-notice-v1-agent-paused-named.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-agent-grants-over-ceiling-named.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-agent-sponsor-reassigned.json", func() any { return new(AccountNoticeV1) }},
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
			"channel-member-v1-via.json":                                     ChannelMembershipViaInvite,
			"channel-member-v1-via-operator-standing.json":                   ChannelMembershipViaOperatorStanding,
			"channel-member-v1-via-agent.json":                               ChannelMembershipViaAdded,
			"channel-member-v1-via-break-glass.json":                         ChannelMembershipViaBreakGlass,
			"channel-member-v1-via-operator-standing-added-by-operator.json": ChannelMembershipViaOperatorStanding,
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
		// operator_standing is about how the add was admitted, not who was
		// added: it is the value of a self-add on standing, and of an add of
		// someone else by a person who did not manage the channel. Neither
		// counts toward a ceiling.
		var self, other ChannelMemberV1
		readFixture(t, "channel-member-v1-via-operator-standing.json", &self)
		readFixture(t, "channel-member-v1-via-operator-standing-added-by-operator.json", &other)
		if self.AddedBy != self.PrincipalID {
			t.Errorf("self-add: added_by %d principal_id %d, want the same principal", self.AddedBy, self.PrincipalID)
		}
		if other.AddedBy == 0 || other.AddedBy == other.PrincipalID {
			t.Errorf("add by an operator: added_by %d principal_id %d, want another principal", other.AddedBy, other.PrincipalID)
		}
		if self.Via.Ordinary() || other.Via.Ordinary() {
			t.Error("a membership by operator standing is an ordinary path, want it never to count")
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
		// The answer is the agent's record under the sponsor the body named.
		var got PutAgentSponsorResponseV1
		readFixture(t, "put-agent-sponsor-response-v1.json", &got)
		if got.Principal.Kind != PrincipalAgent || got.Principal.SponsorID == nil || *got.Principal.SponsorID != r.SponsorID {
			t.Errorf("answer: kind %q sponsor_id %v, want an agent sponsored by %d", got.Principal.Kind, got.Principal.SponsorID, r.SponsorID)
		}
		// And it is the record the principal list shows, not a second view.
		var listed PrincipalAdminV1
		readFixture(t, "principal-admin-v1-agent-sponsor.json", &listed)
		if !reflect.DeepEqual(got.Principal, listed) {
			t.Errorf("answer's principal = %+v, want the listed record %+v", got.Principal, listed)
		}
	})
	t.Run("suspended grants", func(t *testing.T) {
		seen := map[SuspendedGrantReason]bool{}
		forms := map[string]bool{}
		for _, file := range []string{
			"suspended-grant-v1.json", "suspended-grant-v1-capability.json",
			"suspended-grant-v1-operator-standing.json", "suspended-grant-v1-permission.json",
			"suspended-grant-v1-sponsor-lacks-use-voice.json", "suspended-grant-v1-sponsor-lacks-use-camera.json",
			"suspended-grant-v1-sponsor-lacks-share-screen.json",
		} {
			var g SuspendedGrantV1
			readFixture(t, file, &g)
			if err := g.Validate(); err != nil {
				t.Errorf("%s: Validate() = %v, want nil", file, err)
			}
			seen[g.Reason] = true
			switch {
			case g.Capability != "":
				forms["capability"] = true
			case g.ChannelID != 0:
				forms["channel grant"] = true
			case g.Permission != "":
				forms["permission"] = true
			}
		}
		for _, reason := range Vocabularies["SuspendedGrantReason"] {
			if !seen[SuspendedGrantReason(reason)] {
				t.Errorf("no suspended-grant fixture shows the reason %q", reason)
			}
		}
		for _, form := range []string{"capability", "channel grant", "permission"} {
			if !forms[form] {
				t.Errorf("no suspended-grant fixture shows the %s form", form)
			}
		}
		var perm SuspendedGrantV1
		readFixture(t, "suspended-grant-v1-permission.json", &perm)
		if perm.Permission != PermReadAuditLog || perm.Reason != SuspendedGrantSponsorLacksPermission {
			t.Errorf("permission entry = %+v, want read_audit_log, which the sponsor lacks", perm)
		}
	})
	t.Run("manifest answers", func(t *testing.T) {
		var get GetAgentManifestResponseV1
		readFixture(t, "get-agent-manifest-response-v1-suspended.json", &get)
		var put PutAgentManifestResponseV1
		readFixture(t, "put-agent-manifest-response-v1-suspended.json", &put)
		var admin GetAgentManifestResponseV1
		readFixture(t, "get-agent-manifest-response-v1-suspended-permission.json", &admin)
		for name, answer := range map[string]struct {
			manifest  AgentManifestV1
			suspended []SuspendedGrantV1
		}{
			"get":       {get.Manifest, get.Suspended},
			"put":       {put.Manifest, put.Suspended},
			"get admin": {admin.Manifest, admin.Suspended},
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
				if g.Permission != "" && !answer.manifest.HoldsPermission(g.Permission) {
					t.Errorf("%s: suspends permission %q, which the manifest does not list", name, g.Permission)
				}
			}
		}
		// Suspension is per grant for a permission too: the administrator
		// keeps manage_members, and only read_audit_log is listed.
		if len(admin.Suspended) != 1 || admin.Suspended[0].Permission != PermReadAuditLog || !admin.Manifest.HoldsPermission(PermManageMembers) {
			t.Errorf("get admin: suspended = %+v, want read_audit_log alone with manage_members still held", admin.Suspended)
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
		for file, want := range map[string]struct {
			kind      AccountNoticeKind
			agentName string
		}{
			// As the server writes them: each names its agent.
			"account-notice-v1-agent-paused-named.json":              {AccountNoticeKindAgentPausedSponsorLost, "builder"},
			"account-notice-v1-agent-grants-over-ceiling-named.json": {AccountNoticeKindAgentGrantsOverCeiling, "builder"},
			"account-notice-v1-agent-sponsor-reassigned.json":        {AccountNoticeKindAgentSponsorReassigned, "builder"},
			// With no agent named, which is still a notice a client shows.
			"account-notice-v1-agent-paused.json":              {AccountNoticeKindAgentPausedSponsorLost, ""},
			"account-notice-v1-agent-grants-over-ceiling.json": {AccountNoticeKindAgentGrantsOverCeiling, ""},
		} {
			var n AccountNoticeV1
			readFixture(t, file, &n)
			if err := n.Validate(); err != nil {
				t.Errorf("%s: Validate() = %v, want nil", file, err)
			}
			if n.Kind != want.kind || n.AgentName != want.agentName {
				t.Errorf("%s: kind %q agent_name %q, want %q and %q", file, n.Kind, n.AgentName, want.kind, want.agentName)
			}
			// No principal made an agent notice, and none is about a device.
			if n.ByName != "" || n.DeviceName != "" {
				t.Errorf("%s: by_name %q device_name %q, want both empty", file, n.ByName, n.DeviceName)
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
		// The ceiling's refusal names the grant and gives no reason: nothing
		// of where the sponsor is a member or how, of what the sponsor
		// holds, or of whether the channel exists.
		var refused Error
		readFixture(t, "error-delegation-exceeds-sponsor.json", &refused)
		for _, word := range []string{"member", "standing", "exist", "isn't", "is not", "lacks", "hold", "invite", "join"} {
			if strings.Contains(strings.ToLower(refused.Message), word) {
				t.Errorf("message %q says why (%q); the refusal gives no reason", refused.Message, word)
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
	t.Run("suspended grant", func(t *testing.T) {
		// An entry carries the keys of its own form and no other's.
		for _, tt := range []struct {
			grant  SuspendedGrantV1
			absent []string
		}{
			{SuspendedGrantV1{Capability: CapabilityAdminAct, Reason: SuspendedGrantSponsorLacksPermission}, []string{"channel_id", "channel_permission", "permission"}},
			{SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorNotMember}, []string{"capability", "permission"}},
			{SuspendedGrantV1{Permission: PermReadAuditLog, Reason: SuspendedGrantSponsorLacksPermission}, []string{"capability", "channel_id", "channel_permission"}},
		} {
			for _, key := range tt.absent {
				assertNoKey(t, tt.grant, key)
			}
		}
	})
	t.Run("account notice", func(t *testing.T) {
		// The notices published before agents had any carry no agent_name.
		for _, file := range []string{"account-notice-v1.json", "account-notice-v1-kept.json", "account-notice-v1-recovery.json", "account-notice-v1-recovery-code.json"} {
			var n AccountNoticeV1
			decodeFixture(t, file, &n)
			if n.AgentName != "" {
				t.Errorf("%s: agent_name = %q, want empty", file, n.AgentName)
			}
			assertNoKey(t, n, "agent_name")
		}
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
	want := []string{
		"sponsor_lacks_permission", "sponsor_not_member", "sponsor_membership_by_operator_standing",
		"sponsor_lacks_use_voice", "sponsor_lacks_use_camera", "sponsor_lacks_share_screen",
	}
	if got := Vocabularies["SuspendedGrantReason"]; !reflect.DeepEqual(got, want) {
		t.Errorf("Vocabularies[SuspendedGrantReason] = %q, want %q", got, want)
	}
	for _, r := range want {
		if !SuspendedGrantReason(r).Valid() {
			t.Errorf("SuspendedGrantReason(%q).Valid() = false, want true", r)
		}
	}
	for _, r := range []SuspendedGrantReason{"", "sponsor_ceiling", "sponsor_lost", "sponsor_not_eligible", "Sponsor_Not_Member", "sponsor-not-member", "sponsor_membership_by_break_glass", "*",
		"sponsor_lacks_voice", "sponsor_lacks_use_voice ", "SPONSOR_LACKS_USE_CAMERA", "sponsor_lacks_share-screen", "sponsor_lacks_use_screen"} {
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
		{name: "a permission", grant: SuspendedGrantV1{Permission: PermReadAuditLog, Reason: SuspendedGrantSponsorLacksPermission}},
		{name: "another permission", grant: SuspendedGrantV1{Permission: PermManageMembers, Reason: SuspendedGrantSponsorLacksPermission}},

		{name: "nothing named", grant: SuspendedGrantV1{Reason: SuspendedGrantSponsorNotMember}, wantErr: "names nothing"},
		{name: "both forms", grant: SuspendedGrantV1{Capability: CapabilityMessagesPost, ChannelID: 7, ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorNotMember}, wantErr: "an entry names one grant"},
		{name: "a capability and a channel", grant: SuspendedGrantV1{Capability: CapabilityMessagesPost, ChannelID: 7, Reason: SuspendedGrantSponsorNotMember}, wantErr: "an entry names one grant"},
		{name: "unknown capability", grant: SuspendedGrantV1{Capability: "messages.delete", Reason: SuspendedGrantSponsorLacksPermission}, wantErr: `capability "messages.delete"`},
		{name: "a channel with no permission", grant: SuspendedGrantV1{ChannelID: 7, Reason: SuspendedGrantSponsorNotMember}, wantErr: "names no channel_permission"},
		{name: "a permission with no channel", grant: SuspendedGrantV1{ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorNotMember}, wantErr: "channel_id must be positive"},
		{name: "negative channel", grant: SuspendedGrantV1{ChannelID: -7, ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorNotMember}, wantErr: "channel_id must be positive"},
		{name: "unknown channel permission", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: "moderate", Reason: SuspendedGrantSponsorNotMember}, wantErr: `channel_permission "moderate"`},
		// The two vocabularies are kept apart: an operator permission is not a
		// channel permission, and a channel permission is not in the catalog.
		{name: "an operator permission as a channel permission", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermission(PermManageMembers), Reason: SuspendedGrantSponsorLacksPermission}, wantErr: `channel_permission "manage_members"`},
		{name: "a channel permission as a permission", grant: SuspendedGrantV1{Permission: Permission(ChannelPermissionPost), Reason: SuspendedGrantSponsorLacksPermission}, wantErr: `permission "post" is not in the catalog`},
		{name: "unknown permission", grant: SuspendedGrantV1{Permission: "manage_everything", Reason: SuspendedGrantSponsorLacksPermission}, wantErr: `permission "manage_everything" is not in the catalog`},
		{name: "a capability as a permission", grant: SuspendedGrantV1{Permission: Permission(CapabilityAdminAct), Reason: SuspendedGrantSponsorLacksPermission}, wantErr: `permission "admin.act" is not in the catalog`},
		// Exactly one form: a permission beside either of the others is
		// refused, and so are all three.
		{name: "a permission and a capability", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, Permission: PermReadAuditLog, Reason: SuspendedGrantSponsorLacksPermission}, wantErr: "an entry names one grant"},
		{name: "a permission and a channel grant", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionPost, Permission: PermReadAuditLog, Reason: SuspendedGrantSponsorLacksPermission}, wantErr: "an entry names one grant"},
		{name: "a permission and a channel", grant: SuspendedGrantV1{ChannelID: 7, Permission: PermManageChannels, Reason: SuspendedGrantSponsorLacksPermission}, wantErr: "an entry names one grant"},
		{name: "all three forms", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, ChannelID: 7, ChannelPermission: ChannelPermissionPost, Permission: PermReadAuditLog, Reason: SuspendedGrantSponsorLacksPermission}, wantErr: "an entry names one grant"},
		{name: "a permission with no reason", grant: SuspendedGrantV1{Permission: PermReadAuditLog}, wantErr: `reason ""`},
		{name: "no reason", grant: SuspendedGrantV1{Capability: CapabilityAdminAct}, wantErr: `reason ""`},
		{name: "unknown reason", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, Reason: "sponsor_lost"}, wantErr: `reason "sponsor_lost"`},
		// A membership reason is about a channel.
		{name: "a capability, sponsor not a member", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, Reason: SuspendedGrantSponsorNotMember}, wantErr: "is about a channel"},
		{name: "a capability, operator standing", grant: SuspendedGrantV1{Capability: CapabilityAdminAct, Reason: SuspendedGrantSponsorMembershipByOperatorStanding}, wantErr: "is about a channel"},
		{name: "a permission, sponsor not a member", grant: SuspendedGrantV1{Permission: PermReadAuditLog, Reason: SuspendedGrantSponsorNotMember}, wantErr: "is about a channel"},
		{name: "a permission, operator standing", grant: SuspendedGrantV1{Permission: PermReadAuditLog, Reason: SuspendedGrantSponsorMembershipByOperatorStanding}, wantErr: "is about a channel"},

		// The voice reasons (issue #3240) are given only on a voice grant:
		// use_voice on any of the three, the camera and the screen share on
		// voice_talk, the one that publishes.
		{name: "voice.join, sponsor lacks use_voice", grant: SuspendedGrantV1{Capability: CapabilityVoiceJoin, Reason: SuspendedGrantSponsorLacksUseVoice}},
		{name: "voice_listen, sponsor lacks use_voice", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionVoiceListen, Reason: SuspendedGrantSponsorLacksUseVoice}},
		{name: "voice_talk, sponsor lacks use_voice", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionVoiceTalk, Reason: SuspendedGrantSponsorLacksUseVoice}},
		{name: "voice_talk, sponsor lacks use_camera", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionVoiceTalk, Reason: SuspendedGrantSponsorLacksUseCamera}},
		{name: "voice_talk, sponsor lacks share_screen", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionVoiceTalk, Reason: SuspendedGrantSponsorLacksShareScreen}},
		{name: "voice_listen, sponsor not a member", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionVoiceListen, Reason: SuspendedGrantSponsorNotMember}},
		{name: "voice_talk, operator standing", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionVoiceTalk, Reason: SuspendedGrantSponsorMembershipByOperatorStanding}},
		{name: "voice.join, sponsor lacks permission", grant: SuspendedGrantV1{Capability: CapabilityVoiceJoin, Reason: SuspendedGrantSponsorLacksPermission}},

		{name: "a non-voice capability, use_voice", grant: SuspendedGrantV1{Capability: CapabilityMessagesPost, Reason: SuspendedGrantSponsorLacksUseVoice}, wantErr: "names no voice grant"},
		{name: "a non-voice channel grant, use_voice", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorLacksUseVoice}, wantErr: "names no voice grant"},
		{name: "a permission, use_voice", grant: SuspendedGrantV1{Permission: PermReadAuditLog, Reason: SuspendedGrantSponsorLacksUseVoice}, wantErr: "names no voice grant"},
		{name: "voice_listen, use_camera", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionVoiceListen, Reason: SuspendedGrantSponsorLacksUseCamera}, wantErr: "names no voice_talk channel grant"},
		{name: "voice_listen, share_screen", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionVoiceListen, Reason: SuspendedGrantSponsorLacksShareScreen}, wantErr: "names no voice_talk channel grant"},
		{name: "voice.join, use_camera", grant: SuspendedGrantV1{Capability: CapabilityVoiceJoin, Reason: SuspendedGrantSponsorLacksUseCamera}, wantErr: "names no voice_talk channel grant"},
		{name: "voice.join, share_screen", grant: SuspendedGrantV1{Capability: CapabilityVoiceJoin, Reason: SuspendedGrantSponsorLacksShareScreen}, wantErr: "names no voice_talk channel grant"},
		{name: "a post channel grant, use_camera", grant: SuspendedGrantV1{ChannelID: 7, ChannelPermission: ChannelPermissionPost, Reason: SuspendedGrantSponsorLacksUseCamera}, wantErr: "names no voice_talk channel grant"},
		{name: "a permission, share_screen", grant: SuspendedGrantV1{Permission: PermShareScreen, Reason: SuspendedGrantSponsorLacksShareScreen}, wantErr: "names no voice_talk channel grant"},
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
	if e := get.Suspended[0]; e.Capability != "" || e.ChannelID != 0 || e.ChannelPermission != "" || e.Permission != "" {
		t.Errorf("entry = %+v, want none of the three forms", e)
	}
	// A permission this version's catalog does not have is kept by its name:
	// the catalog is client-tolerant, and only a producer calls Validate.
	var later SuspendedGrantV1
	if err := json.Unmarshal([]byte(`{"permission":"a_later_permission","reason":"sponsor_lacks_permission"}`), &later); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if later.Permission != "a_later_permission" || later.Validate() == nil {
		t.Errorf("entry = %+v, want the name kept for a reader and refused of a producer", later)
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

// A row with a sponsor is an agent's act, so two identities are on it: its
// actor is a principal in the same form, and is not the sponsor. A row with
// no sponsor keeps a free-text actor, as it was published.
func TestAuditEventSponsorActorValidate(t *testing.T) {
	base := AuditEventV1{
		Schema: AuditEventSchemaV1, ID: 61, Action: "approval_created",
		Subject: "approval:14", CreatedAt: NewTimestamp(time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)),
	}
	for _, tt := range []struct {
		actor, sponsor string
		wantErr        string
	}{
		{"principal:9", "principal:2", ""},
		{"principal:2", "principal:9", ""},
		{"principal:9223372036854775807", "principal:1", ""},
		// Nobody sponsors themselves.
		{"principal:9", "principal:9", "as its own sponsor"},
		{"principal:1", "principal:1", "as its own sponsor"},
		// Only a principal's row names a sponsor.
		{"system", "principal:2", "its actor must be"},
		{"", "principal:2", "its actor must be"},
		{"hook:3", "principal:2", "its actor must be"},
		{"account:9", "principal:2", "its actor must be"},
		{"builder", "principal:2", "its actor must be"},
		{"9", "principal:2", "its actor must be"},
		// The actor is in the canonical form, so the two cannot be one
		// principal spelled twice.
		{"principal:09", "principal:9", "its actor must be"},
		{"principal:+9", "principal:9", "its actor must be"},
		{"principal:9 ", "principal:9", "its actor must be"},
		{" principal:9", "principal:9", "its actor must be"},
		{"Principal:9", "principal:9", "its actor must be"},
		{"principal:0", "principal:2", "its actor must be"},
		{"principal:9223372036854775808", "principal:2", "its actor must be"},
		// The sponsor's own form is judged first.
		{"system", "nick", "sponsor must be"},
		// With no sponsor the actor is not judged.
		{"system", "", ""},
		{"", "", ""},
		{"builder", "", ""},
		{"principal:09", "", ""},
	} {
		e := base
		e.Actor, e.Sponsor = tt.actor, tt.sponsor
		err := e.Validate()
		switch {
		case tt.wantErr == "" && err != nil:
			t.Errorf("actor %q sponsor %q: Validate() = %v, want nil", tt.actor, tt.sponsor, err)
		case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
			t.Errorf("actor %q sponsor %q: Validate() = %v, want an error containing %q", tt.actor, tt.sponsor, err, tt.wantErr)
		}
	}
}

// Only the agent notices name an agent, and an agent notice names nobody
// else. Every notice published before them is still valid.
func TestAccountNoticeAgentNameValidate(t *testing.T) {
	at := NewTimestamp(time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC))
	agentKinds := []AccountNoticeKind{
		AccountNoticeKindAgentPausedSponsorLost, AccountNoticeKindAgentGrantsOverCeiling, AccountNoticeKindAgentSponsorReassigned,
	}
	for _, kind := range agentKinds {
		for _, tt := range []struct {
			name    string
			notice  AccountNoticeV1
			wantErr string
		}{
			{"named", AccountNoticeV1{AgentName: "builder"}, ""},
			// The name is optional on the wire.
			{"no name", AccountNoticeV1{}, ""},
			{"by_name", AccountNoticeV1{ByName: "admin", AgentName: "builder"}, "must not carry by_name"},
			{"by_name and no agent", AccountNoticeV1{ByName: "admin"}, "must not carry by_name"},
			{"device_name", AccountNoticeV1{DeviceName: "Workstation", AgentName: "builder"}, "must not carry device_name"},
			{"device_name and no agent", AccountNoticeV1{DeviceName: "Workstation"}, "must not carry device_name"},
			{"both", AccountNoticeV1{ByName: "admin", DeviceName: "Workstation", AgentName: "builder"}, "must not carry by_name"},
		} {
			n := tt.notice
			n.ID, n.Kind, n.At = 11, kind, at
			err := n.Validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("%s, %s: Validate() = %v, want nil", kind, tt.name, err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("%s, %s: Validate() = %v, want an error containing %q", kind, tt.name, err, tt.wantErr)
			}
		}
	}
	// No other kind can be made to name an agent, whatever else it carries.
	for _, n := range []AccountNoticeV1{
		{Kind: AccountNoticeKindPasswordSetByLink, ByName: "admin"},
		{Kind: AccountNoticeKindOperatorSignInKept, DeviceName: "Workstation"},
		{Kind: AccountNoticeKindRecoveryRequested},
		{Kind: AccountNoticeKindPasswordResetWithRecoveryCode},
	} {
		n.ID, n.At = 11, at
		if err := n.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", n.Kind, err)
		}
		n.AgentName = "builder"
		if err := n.Validate(); err == nil || !strings.Contains(err.Error(), "must not carry agent_name") {
			t.Errorf("%s naming an agent: Validate() = %v, want it refused", n.Kind, err)
		}
	}
	// The agent kinds are exactly the vocabulary's agent_ values, so a kind
	// added later is classed on purpose: it names no agent until it is listed.
	for _, kind := range Vocabularies["AccountNoticeKind"] {
		if got, want := AccountNoticeKind(kind).aboutAgent(), strings.HasPrefix(kind, "agent_"); got != want {
			t.Errorf("AccountNoticeKind(%q).aboutAgent() = %v, want %v", kind, got, want)
		}
	}
	if AccountNoticeKind("agent_later_kind").aboutAgent() || AccountNoticeKind("").aboutAgent() {
		t.Error("an unknown kind is an agent notice, want it to name no agent")
	}
	// Nothing published is refused by the stricter check.
	for _, file := range []string{
		"account-notice-v1.json", "account-notice-v1-kept.json", "account-notice-v1-recovery.json", "account-notice-v1-recovery-code.json",
	} {
		var n AccountNoticeV1
		readFixture(t, file, &n)
		if err := n.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", file, err)
		}
	}
	var list ListAccountNoticesResponseV1
	readFixture(t, "list-account-notices-response-v1.json", &list)
	for _, n := range list.Notices {
		if err := n.Validate(); err != nil {
			t.Errorf("list-account-notices-response-v1.json: notice %d: Validate() = %v, want nil", n.ID, err)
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
	// A list, not a map: the pause's audit action and its notice share a name,
	// and so do the reassignment's.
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
		{string(AccountNoticeKindAgentSponsorReassigned), "agent_sponsor_reassigned"},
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
		"agent_paused_sponsor_lost", "agent_grants_over_ceiling", "agent_sponsor_reassigned",
		"passkey_added", "passkey_removed",
		"two_factor_removed", "two_factor_enrolled", "operator_joined_by_standing", "operator_granted_manages_by_standing",
	}
	if got := Vocabularies["AccountNoticeKind"]; !reflect.DeepEqual(got, want) {
		t.Errorf("Vocabularies[AccountNoticeKind] = %q, want %q", got, want)
	}
	for _, k := range []AccountNoticeKind{AccountNoticeKindAgentPausedSponsorLost, AccountNoticeKindAgentGrantsOverCeiling, AccountNoticeKindAgentSponsorReassigned} {
		if !k.Valid() {
			t.Errorf("AccountNoticeKind(%q).Valid() = false, want true", k)
		}
	}
	for _, k := range []AccountNoticeKind{"agent_paused", "agent_grant_suspended", "sponsor_lost", "agent_grants_over_ceiling ", "agent_sponsor_set", "agent_sponsors_backfilled", "agent_reassigned"} {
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
// manifest answers, agent_name on a person's own account notice; and
// sponsor_id and agent_name on an agent scope request (issue #3151), which
// only its requester and holders of manage_members read; and sponsor and
// suspended on an agent's preview (issue #3252), which only a holder of
// manage_members and manage_channels reads, suspended for an owner or the
// sponsor alone, as on the manifest answers. No shape a plain
// member reads (whoami, the member directory, a message's author) gained one.
func TestAgentSponsorFieldsOnlyWhereDocumented(t *testing.T) {
	allowed := map[string][]string{
		"via":        {"ChannelMemberV1"},
		"sponsor_id": {"AgentScopeRequestV1", "PrincipalAdminV1", "PutAgentSponsorRequestV1"},
		"sponsor":    {"AuditEventV1", "PreviewAgentV1"},
		"suspended":  {"GetAgentManifestResponseV1", "PreviewAgentV1", "PutAgentManifestResponseV1"},
		"agent_name": {"AccountNoticeV1", "AgentScopeRequestV1"},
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
