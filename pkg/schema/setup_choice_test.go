package schema

import (
	"encoding/json"
	"strings"
	"testing"
)

// The wire shapes of Permissions V2 B1 (issue #2674,
// docs/design/permissions-v2/03-design.md §4.1 to §4.3): all additive, so no
// published fixture changes and no version moves.

func TestSetupChoiceGoldenFixtures(t *testing.T) {
	for _, tt := range []struct {
		file string
		new  func() any
	}{
		// A new server: pending, the defaults, invite-only with member links
		// on for members, so the new warning is raised.
		{"permissions-response-v1-setup-pending.json", func() any { return new(PermissionsResponseV1) }},
		{"permissions-setup-request-v1.json", func() any { return new(PermissionsSetupRequestV1) }},
		{"permissions-setup-request-v1-restricted.json", func() any { return new(PermissionsSetupRequestV1) }},
		{"error-setup-already-chosen.json", func() any { return new(Error) }},
		{"join-settings-response-v1-members-can-invite.json", func() any { return new(JoinSettingsResponseV1) }},
		// The admin door's get_permissions output: the route's body,
		// verbatim, so it carries setup_choice too.
		{"admin-action-result-v1-get-permissions.json", func() any { return new(AdminActionResultV1) }},
	} {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

// The fixtures are valid documents, carrying the values they exist to show.
func TestSetupChoiceFixturesValidate(t *testing.T) {
	for file, want := range map[string]SetupChoice{
		"permissions-setup-request-v1.json":            SetupChoiceOpen,
		"permissions-setup-request-v1-restricted.json": SetupChoiceRestricted,
	} {
		t.Run(file, func(t *testing.T) {
			var r PermissionsSetupRequestV1
			readFixture(t, file, &r)
			if err := r.Validate(); err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
			if r.Choice != want {
				t.Errorf("choice = %q, want %q", r.Choice, want)
			}
		})
	}
	t.Run("permissions-response-v1-setup-pending.json", func(t *testing.T) {
		var r PermissionsResponseV1
		readFixture(t, "permissions-response-v1-setup-pending.json", &r)
		if r.SetupChoice != SetupChoicePending {
			t.Errorf("setup_choice = %q, want pending", r.SetupChoice)
		}
		if len(r.Warnings) != 1 || r.Warnings[0] != PermissionsWarningMemberLinksWhileInviteOnly {
			t.Errorf("warnings = %v, want [member_links_while_invite_only]", r.Warnings)
		}
		// A published fixture: the whole catalog as its server knew it (twelve
		// rows, before create_temporary_rooms, #3230).
		if err := catalogPrefix(rowPermissions(r.Rows)); err != nil || len(r.Rows) < 12 {
			t.Errorf("%d rows (%v), want the catalog of a twelve-permission server or later", len(r.Rows), err)
		}
		for i, row := range r.Rows {
			if row.Permission != Permissions[i] {
				t.Fatalf("rows[%d] = %s, want %s", i, row.Permission, Permissions[i])
			}
			for _, c := range []struct {
				role  PermissionRole
				value bool
			}{{PermissionRoleMember, row.Member}, {PermissionRoleOperator, row.Operator}} {
				want := row.Permission.Default(c.role)
				if fixed, v := row.Permission.Fixed(c.role); fixed {
					want = v
				}
				if c.value != want {
					t.Errorf("%s %s = %v, want %v: a pending server answers the defaults", row.Permission, c.role, c.value, want)
				}
			}
		}
	})
	t.Run("join-settings-response-v1-members-can-invite.json", func(t *testing.T) {
		var r JoinSettingsResponseV1
		readFixture(t, "join-settings-response-v1-members-can-invite.json", &r)
		if r.Settings.OpenJoining != OpenJoiningOff || len(r.Warnings) != 1 || r.Warnings[0] != JoinWarningMembersCanInvite {
			t.Errorf("open_joining %q, warnings %v; want off and [members_can_invite]", r.Settings.OpenJoining, r.Warnings)
		}
	})
	t.Run("error-setup-already-chosen.json", func(t *testing.T) {
		var e Error
		readFixture(t, "error-setup-already-chosen.json", &e)
		if e.Code != ErrorCodeSetupAlreadyChosen {
			t.Errorf("code = %q, want %q", e.Code, ErrorCodeSetupAlreadyChosen)
		}
	})
	t.Run("admin-action-result-v1-get-permissions.json", func(t *testing.T) {
		var r AdminActionResultV1
		readFixture(t, "admin-action-result-v1-get-permissions.json", &r)
		if err := r.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
		var body PermissionsResponseV1
		if err := json.Unmarshal(r.Result, &body); err != nil {
			t.Fatal(err)
		}
		if body.SetupChoice != SetupChoiceExisting {
			t.Errorf("result.setup_choice = %q, want existing", body.SetupChoice)
		}
	})
}

func TestSetupChoiceValues(t *testing.T) {
	for _, tt := range []struct {
		choice           SetupChoice
		valid, choosable bool
	}{
		{SetupChoicePending, true, false},
		{SetupChoiceOpen, true, true},
		{SetupChoiceRestricted, true, true},
		{SetupChoiceExisting, true, false},
		{"", false, false},
		{"private", false, false},
		{"OPEN", false, false},
	} {
		t.Run(string(tt.choice), func(t *testing.T) {
			if got := tt.choice.Valid(); got != tt.valid {
				t.Errorf("Valid() = %v, want %v", got, tt.valid)
			}
			if got := tt.choice.Choosable(); got != tt.choosable {
				t.Errorf("Choosable() = %v, want %v", got, tt.choosable)
			}
		})
	}
	if !PermissionsWarningMemberLinksWhileInviteOnly.Valid() || !JoinWarningMembersCanInvite.Valid() {
		t.Error("a B1 warning is not in its vocabulary")
	}
	// Each warning belongs to its own vocabulary only.
	if JoinWarning(PermissionsWarningMemberLinksWhileInviteOnly).Valid() || PermissionsWarning(JoinWarningMembersCanInvite).Valid() {
		t.Error("a B1 warning is in the other warning vocabulary")
	}
}

func TestPermissionsSetupRequestV1Validate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		req     PermissionsSetupRequestV1
		wantErr string
	}{
		{"open", PermissionsSetupRequestV1{Choice: SetupChoiceOpen, Revision: 1}, ""},
		{"restricted at a later revision", PermissionsSetupRequestV1{Choice: SetupChoiceRestricted, Revision: 7}, ""},
		{"pending is not a choice", PermissionsSetupRequestV1{Choice: SetupChoicePending, Revision: 1}, "choice must be one of: open, restricted"},
		{"existing is the migration's", PermissionsSetupRequestV1{Choice: SetupChoiceExisting, Revision: 1}, "choice must be one of"},
		{"unknown choice", PermissionsSetupRequestV1{Choice: "private", Revision: 1}, "choice must be one of"},
		{"no choice", PermissionsSetupRequestV1{Revision: 1}, "choice must be one of"},
		{"no revision", PermissionsSetupRequestV1{Choice: SetupChoiceOpen}, "revision must be positive"},
		{"negative revision", PermissionsSetupRequestV1{Choice: SetupChoiceOpen, Revision: -1}, "revision must be positive"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.req.Validate(), tt.wantErr)
		})
	}
}

func TestSetupChoiceCodes(t *testing.T) {
	for got, want := range map[string]string{
		ErrorCodeSetupAlreadyChosen:  "setup_already_chosen",
		AuditActionSetupChosen:       "setup_chosen",
		AuditActionPermissionsFrozen: "permissions_frozen",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// setup_choice is optional: an answer without it is byte-for-byte what it
// was, every published fixture included (schema-compat), and a reader
// accepts a document from a server before B1, or one with a later choice.
func TestSetupChoiceOptional(t *testing.T) {
	raw, err := json.Marshal(PermissionsResponseV1{Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "setup_choice") {
		t.Errorf("Marshal = %s, want setup_choice omitted when unset", raw)
	}
	var before PermissionsResponseV1
	readFixture(t, "permissions-response-v1.json", &before)
	if before.SetupChoice != "" {
		t.Errorf("a document from before B1 reads setup_choice %q, want empty", before.SetupChoice)
	}
	var later PermissionsResponseV1
	if err := json.Unmarshal([]byte(`{"revision":3,"rows":[],"presets":[],"editable":[],"warnings":[],`+
		`"updated_at":"2026-12-09T09:00:00.000Z","setup_choice":"a_later_choice"}`), &later); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if later.SetupChoice != "a_later_choice" || later.SetupChoice.Valid() {
		t.Errorf("setup_choice = %q, want the unknown value kept by name", later.SetupChoice)
	}
	if TSVocabularyModes["SetupChoice"] != TSTolerant {
		t.Error("SetupChoice is strict; its contract says a client shows a value it does not know by its name")
	}
}
