package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestAdminPermissionsDryRun walks `--dry-run` (Permissions V2 B7a, issue
// #3250) over every command that takes it, against a real server: each
// prints the consequences and "nothing was changed", asks nothing, and the
// document and the brakes are as they were afterwards. A refusal is the real
// write's.
func TestAdminPermissionsDryRun(t *testing.T) {
	e := newPermsEnv(t)
	member := fmt.Sprint(e.memberID)
	steps := []struct {
		name       string
		who        string
		args       []string
		wantErr    string
		wantOutHas []string
		wantOutNot []string
	}{
		{name: "a cell", who: "owner", args: []string{"permissions", "set", "--dry-run", "--members", "off", "use_camera"},
			wantOutHas: []string{"mallory", "would lose the camera\n", "dry run: nothing was changed\n"},
			wantOutNot: []string{"revision 2"}},
		{name: "a limit", who: "owner", args: []string{"permissions", "limits", "--dry-run", "set", "channels_per_day", "3"},
			wantOutHas: []string{"channels_per_day would go from 10 to 3\n", "dry run: nothing was changed\n"}},
		{name: "a profile, with no question", who: "owner", args: []string{"permissions", "profile", "--dry-run", "private"},
			wantOutHas: []string{"the private profile changes:\n", "the member profile would go from none to private\n",
				"would see only the people they share a channel with", "dry run: nothing was changed\n"},
			wantOutNot: []string{"chose the"}},
		{name: "a preset", who: "owner", args: []string{"permissions", "preset", "--dry-run", "personal"},
			wantOutHas: []string{"the member profile would go from none to private\n", "dry run: nothing was changed\n"}},
		{name: "refused as the write is", who: "operator-1", args: []string{"permissions", "set", "--dry-run", "--members", "off", "use_camera"},
			wantErr: "(permission: change_server_settings)"},
		{name: "nothing was written", who: "owner", args: []string{"permissions", "show"},
			wantOutHas: []string{"revision: 1\n", "use_camera               on       on", "profile: none stored yet\n",
				"channels_per_day                   -    10       10         10"}},
		{name: "the voice brake", who: "owner", args: []string{"principal", "voice", "--dry-run", member, "off"},
			wantOutHas: []string{"mallory would lose voice\n", "mallory would lose screen share\n", "dry run: nothing was changed\n"}},
		{name: "voice is still on", who: "owner", args: []string{"principal", "voice", member, "on"},
			wantOutHas: []string{"voice was already on"}},
		{name: "the invite brake", who: "owner", args: []string{"principal", "invite-permission", "--dry-run", member, "on"},
			wantOutHas: []string{"it would change nothing for anyone now\n", "dry run: nothing was changed\n"}},
		{name: "a brake already set", who: "owner", args: []string{"principal", "invite-permission", "--dry-run", member, "off"},
			wantOutHas: []string{"already has that setting; it would change nothing\n"}},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			stdout, _, err := e.admin(t, e.token(st.who), "", st.args...)
			if st.wantErr == "" {
				if err != nil {
					t.Fatalf("run: %v", err)
				}
			} else if err == nil || !strings.Contains(ErrorLine(err), st.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, st.wantErr)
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
		})
	}
}

// TestAdminPermissionsDryRunJSON: --json prints the server's dry-run answer
// alone.
func TestAdminPermissionsDryRunJSON(t *testing.T) {
	e := newPermsEnv(t)
	stdout, _, err := e.admin(t, e.token("owner"), "", "permissions", "set", "--json", "--dry-run", "--members", "off", "use_camera")
	if err != nil {
		t.Fatal(err)
	}
	var out schema.PermissionsDryRunResponseV1
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if !out.DryRun || out.Document.Revision != 2 || out.Consequences.LoseCamera.Count == 0 {
		t.Errorf("answer = %+v, want a dry run of revision 2 that takes the camera from someone", out)
	}
}

// consequencesText names who the server named and counts the rest.
func TestConsequencesText(t *testing.T) {
	people := func(others int, names ...string) schema.PermissionPeopleV1 {
		p := schema.PermissionPeopleV1{Count: len(names) + others, Others: others, Named: []schema.PermissionPersonV1{}}
		for i, n := range names {
			p.Named = append(p.Named, schema.PermissionPersonV1{ID: int64(i + 1), Name: n})
		}
		return p
	}
	for _, tt := range []struct {
		name string
		c    schema.PermissionConsequencesV1
		want string
	}{
		{"nothing", schema.PermissionConsequencesV1{}, "it would change nothing for anyone now\n"},
		{"links with an unseen maker", schema.PermissionConsequencesV1{
			MemberLinksSuspended: schema.PermissionLinksConsequenceV1{Links: 7, Makers: people(2, "ann")},
		}, "would stop 7 member link(s) made by ann, 2 others\n"},
		{"only others", schema.PermissionConsequencesV1{LoseVoice: people(1)}, "1 other would lose voice\n"},
		{"a name with a control character", schema.PermissionConsequencesV1{DirectoryNarrowed: people(0, "bad\nname")},
			`bad\nname would see only the people they share a channel with in the member directory` + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := consequencesText(tt.c); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
