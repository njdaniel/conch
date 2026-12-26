package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/setupchoice"
	"github.com/njdaniel/conch/pkg/schema"
)

// `conch admin permissions setup` (Permissions V2 B1b, issue #2675), against
// a real conchd handler: a client of PUT /v1/permissions/setup. It prints
// what the choice says and turns off before it applies, restricted's hidden
// directory included; the server decides who may choose and when.

// setupChoiceOf reads the server's stored setup choice through the API.
func setupChoiceOf(t *testing.T, e *permsEnv) schema.SetupChoice {
	t.Helper()
	out, _, err := e.admin(t, e.operatorToken, "", "permissions", "show", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc schema.PermissionsResponseV1
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return doc.SetupChoice
}

func TestAdminPermissionsSetup(t *testing.T) {
	e := newPermsEnv(t)
	restricted := setupchoice.Description(schema.SetupChoiceRestricted)
	steps := []struct {
		name       string
		who        string
		stdin      string
		args       []string
		wantOut    string
		wantOutHas []string
		wantOutNot []string
		wantErr    string
		// wantChoice is the stored choice afterwards.
		wantChoice schema.SetupChoice
	}{
		{name: "--help lists what each choice turns off", who: "owner", args: []string{"permissions", "setup", "--help"},
			wantOutHas: []string{"usage: conch admin permissions setup", setupchoice.Description(schema.SetupChoiceOpen), restricted,
				setupchoice.TurnsOff(schema.SetupChoiceRestricted), setupchoice.DirectorySentence},
			wantChoice: schema.SetupChoicePending},
		{name: "not a choice", who: "owner", args: []string{"permissions", "setup", "--yes", "pending"},
			wantErr: "pending is not a setup choice", wantChoice: schema.SetupChoicePending},
		{name: "no choice given", who: "owner", args: []string{"permissions", "setup"},
			wantErr: "expected <open|restricted>", wantChoice: schema.SetupChoicePending},
		{name: "a member is refused", who: "member", args: []string{"permissions", "setup", "--yes", "open"},
			wantErr: "forbidden", wantChoice: schema.SetupChoicePending},
		{name: "an operator who is not an owner is refused", who: "operator-1", args: []string{"permissions", "setup", "--yes", "restricted"},
			wantErr: "owner required", wantChoice: schema.SetupChoicePending},
		{name: "declined after the description", who: "owner", stdin: "n\n", args: []string{"permissions", "setup", "restricted"},
			wantOutHas: []string{restricted, setupchoice.DirectorySentence, "it changes:\n",
				"  see_member_directory: members on -> off", "  make_member_links: members on -> off"},
			wantOutNot: []string{"chose", "use_voice"},
			wantErr:    "not chosen", wantChoice: schema.SetupChoicePending},
		{name: "confirmed", who: "owner", stdin: "y\n", args: []string{"permissions", "setup", "restricted"},
			wantOutHas: []string{restricted, "chose restricted (revision 2)\n"}, wantChoice: schema.SetupChoiceRestricted},
		{name: "a second choice is refused", who: "owner", args: []string{"permissions", "setup", "--yes", "open"},
			wantErr: "the setup choice has already been made", wantChoice: schema.SetupChoiceRestricted},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			stdout, _, err := e.admin(t, e.token(st.who), st.stdin, st.args...)
			if st.wantErr == "" {
				if err != nil {
					t.Fatalf("run: %v", err)
				}
			} else if err == nil || !strings.Contains(ErrorLine(err), st.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, st.wantErr)
			}
			if st.wantOut != "" && stdout != st.wantOut {
				t.Errorf("stdout = %q\nwant     %q", stdout, st.wantOut)
			}
			for _, frag := range st.wantOutHas {
				if !strings.Contains(stdout, frag) {
					t.Errorf("stdout = %q, want it to contain %q", stdout, frag)
				}
			}
			for _, frag := range st.wantOutNot {
				if strings.Contains(stdout, frag) {
					t.Errorf("stdout = %q, must not contain %q", stdout, frag)
				}
			}
			if got := setupChoiceOf(t, e); got != st.wantChoice {
				t.Errorf("setup choice = %q, want %s", got, st.wantChoice)
			}
		})
	}
}

// TestAdminPermissionsSetupJSON: --json prints the server's document alone,
// and the description goes to standard error, still before the choice.
func TestAdminPermissionsSetupJSON(t *testing.T) {
	e := newPermsEnv(t)
	stdout, stderr, err := e.admin(t, e.operatorToken, "", "permissions", "setup", "--json", "--yes", "open")
	if err != nil {
		t.Fatal(err)
	}
	var doc schema.PermissionsResponseV1
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	// Open stores the Community profile (D-B6-2), which turns private
	// channels off on a default server; the cap's default is already 10.
	if doc.SetupChoice != schema.SetupChoiceOpen || doc.Revision != 2 || doc.Profile != schema.ProfileCommunity {
		t.Errorf("document = choice %q revision %d profile %q; want open, 2, community", doc.SetupChoice, doc.Revision, doc.Profile)
	}
	if !strings.Contains(stderr, setupchoice.Description(schema.SetupChoiceOpen)) ||
		!strings.Contains(stderr, "  create_private_channels: members on -> off") || strings.Contains(stderr, "channels_per_member") {
		t.Errorf("stderr = %q, want the description and the one cell open changes here", stderr)
	}
}

// TestAdminPermissionsSetupShowsTheRealDiff: the preview is this server's
// member column against the choice, by the server's rule (the security
// review of 3585447d): with member voice, screen share and camera turned
// off while pending, restricted keeps them off and does not list them, and
// open lists turning them back on. Nothing is chosen.
func TestAdminPermissionsSetupShowsTheRealDiff(t *testing.T) {
	e := newPermsEnv(t)
	// The reviewer's scenario: voice, screen share and camera off for
	// members (the dependents first).
	for _, perm := range []string{"share_screen", "use_camera", "use_voice"} {
		if _, _, err := e.admin(t, e.operatorToken, "", "permissions", "set", "--members", "off", perm); err != nil {
			t.Fatalf("turn member %s off: %v", perm, err)
		}
	}
	for _, tt := range []struct {
		choice      string
		has, hasNot []string
	}{
		// Neither choice touches create_temporary_rooms (D-B3-7), although
		// open chooses Community, which names it.
		{"restricted", []string{"  see_member_directory: members on -> off"}, []string{"use_voice", "share_screen", "use_camera", "create_temporary_rooms"}},
		{"open", []string{"  use_voice: members off -> on", "  share_screen: members off -> on", "  use_camera: members off -> on"},
			[]string{"see_member_directory: members", "create_temporary_rooms"}},
	} {
		t.Run(tt.choice, func(t *testing.T) {
			stdout, _, err := e.admin(t, e.operatorToken, "n\n", "permissions", "setup", tt.choice)
			if err == nil || !strings.Contains(ErrorLine(err), "not chosen") {
				t.Fatalf("error = %v, want not chosen", err)
			}
			for _, frag := range tt.has {
				if !strings.Contains(stdout, frag) {
					t.Errorf("stdout = %q, want it to contain %q", stdout, frag)
				}
			}
			for _, frag := range tt.hasNot {
				if strings.Contains(stdout, frag) {
					t.Errorf("stdout = %q, must not contain %q", stdout, frag)
				}
			}
		})
	}
	if got := setupChoiceOf(t, e); got != schema.SetupChoicePending {
		t.Errorf("setup choice = %q, want pending", got)
	}
}
