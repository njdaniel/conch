package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestAdminPermissionsProfile walks `permissions profile` through one
// server's life (Permissions V2 B6, issue #3159): the consequences are
// spelled out before anything is sent, a decline sends nothing, a choice
// stores the label, and a later edit makes it custom.
func TestAdminPermissionsProfile(t *testing.T) {
	e := newPermsEnv(t)
	steps := []struct {
		name       string
		who        string
		stdin      string
		args       []string
		wantErr    string
		wantOut    string
		wantOutHas []string
		wantOutNot []string
	}{
		{name: "an unknown profile", who: "owner", args: []string{"permissions", "profile", "--yes", "family"},
			wantErr: "family is not a member profile you can choose (choose private, community or workplace)"},
		{name: "custom is the server's", who: "owner", args: []string{"permissions", "profile", "--yes", "custom"},
			wantErr: "custom is not a member profile you can choose"},
		{name: "private declined", who: "owner", stdin: "n\n", args: []string{"permissions", "profile", "private"},
			wantOutHas: []string{"the private profile changes:\n",
				"  create_public_channels: members on -> off\n", "  make_member_links: members on -> off\n",
				"  see_member_directory: members on -> off\n", "  channels_per_member: 10 -> 0\n",
				"It turns off for members: create_public_channels, create_private_channels, make_member_links, see_member_directory.\n",
				"Members won't see a list of everyone on the server",
				"The operator column does not change."},
			wantOutNot: []string{"chose"}, wantErr: "not chosen"},
		{name: "nothing changed by the decline", who: "owner", args: []string{"permissions", "show"},
			wantOutHas: []string{"revision: 1\n", "profile: none stored yet\n"}},
		{name: "an operator without change_server_settings", who: "operator-1", args: []string{"permissions", "profile", "--yes", "workplace"},
			wantErr: "(permission: change_server_settings)"},
		{name: "workplace confirmed", who: "owner", stdin: "y\n", args: []string{"permissions", "profile", "workplace"},
			wantOutHas: []string{"  make_member_links: members on -> off\n", "  channels_per_member: 10 -> 25\n",
				// Workplace by name turns create_temporary_rooms on (#3230).
				"  create_temporary_rooms: members off -> on\n",
				"It turns off for members: make_member_links.\n", "chose the workplace profile (revision 2)\n"},
			wantOutNot: []string{"see_member_directory", "Members won't see"}},
		{name: "show the label", who: "owner", args: []string{"permissions", "show"},
			wantOutHas: []string{"profile: workplace\n", "channels_per_member                25   10       25         -\n"}},
		{name: "workplace again", who: "owner", args: []string{"permissions", "profile", "workplace"},
			wantOut: "the server already has the workplace profile; nothing to change\n"},
		{name: "an edit to a member cell", who: "owner", args: []string{"permissions", "set", "--members", "off", "use_camera"},
			wantOutHas: []string{"use_camera: members off, operators on (revision 3)\n"}},
		{name: "the label is custom", who: "owner", args: []string{"permissions", "show"},
			wantOutHas: []string{"profile: custom (edited since a profile was stored)\n"}},
		// The group preset chooses Community but leaves create_temporary_rooms
		// as it stands (D-B3-7), on here since Workplace: the preview says
		// nothing of it.
		{name: "the group preset leaves temporary rooms", who: "owner", stdin: "n\n", args: []string{"permissions", "preset", "group"},
			wantOutHas: []string{"the group preset chooses the community profile"},
			wantOutNot: []string{"create_temporary_rooms"}, wantErr: "not applied"},
		{name: "community by name previews temporary rooms staying on", who: "owner", stdin: "n\n", args: []string{"permissions", "profile", "community"},
			wantOutNot: []string{"create_temporary_rooms"}, wantErr: "not chosen"},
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
		})
	}
}

// TestAdminPermissionsProfileJSON: --json prints the server's document
// alone, and the consequences go to standard error first.
func TestAdminPermissionsProfileJSON(t *testing.T) {
	e := newPermsEnv(t)
	stdout, stderr, err := e.admin(t, e.token("owner"), "", "permissions", "profile", "--json", "--yes", "community")
	if err != nil {
		t.Fatal(err)
	}
	var doc schema.PermissionsResponseV1
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if doc.Profile != schema.ProfileCommunity || doc.Revision != 2 || len(doc.Profiles) != len(schema.MemberProfiles) {
		t.Errorf("document = profile %q revision %d, %d profiles", doc.Profile, doc.Revision, len(doc.Profiles))
	}
	if !strings.HasPrefix(stderr, "the community profile changes:\n  create_private_channels: members on -> off\n") {
		t.Errorf("stderr = %q, want the consequences", stderr)
	}
}

// TestAdminPermissionsProfileSendsPreviewedValues: the PUT carries the
// values the preview was made from, so a server whose table changed after
// the GET refuses with permissions_stale instead of applying values nobody
// was shown (the security review of #3159).
func TestAdminPermissionsProfileSendsPreviewedValues(t *testing.T) {
	for _, tt := range []struct {
		name string
		// alter changes the profiles the GET answers, as a server whose
		// table moved between the read and the write.
		alter   func(*schema.PermissionsResponseV1)
		wantErr bool
	}{
		{name: "the previewed values go with the choice", alter: func(*schema.PermissionsResponseV1) {}},
		{name: "a table that changed since the preview", wantErr: true, alter: func(doc *schema.PermissionsResponseV1) {
			for i := range doc.Profiles {
				for j := range doc.Profiles[i].Limits {
					v := int64(20)
					doc.Profiles[i].Limits[j].Value = &v
				}
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newPermsEnv(t)
			target, err := url.Parse(e.url)
			if err != nil {
				t.Fatal(err)
			}
			proxy := httputil.NewSingleHostReverseProxy(target)
			var mu sync.Mutex
			var shown, sent *schema.MemberProfileV1
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/permissions":
					c, err := NewClient(e.url, nil)
					if err != nil {
						t.Error(err)
						return
					}
					doc, err := c.WithToken(e.operatorToken).GetPermissions(r.Context())
					if err != nil {
						t.Error(err)
						return
					}
					tt.alter(&doc)
					mu.Lock()
					for i := range doc.Profiles {
						if doc.Profiles[i].Profile == schema.ProfileWorkplace {
							shown = &doc.Profiles[i]
						}
					}
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(doc)
					return
				case r.Method == http.MethodPut && r.URL.Path == "/v1/permissions":
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						return
					}
					var req schema.PutPermissionsRequestV1
					if err := json.Unmarshal(body, &req); err != nil {
						t.Error(err)
					}
					mu.Lock()
					sent = req.ProfileValues
					mu.Unlock()
					r.Body = io.NopCloser(bytes.NewReader(body))
				}
				proxy.ServeHTTP(w, r)
			}))
			defer front.Close()

			t.Setenv("CONCH_TOKEN", e.operatorToken)
			_, _, err = runCLI(t, "", "admin", "permissions", "profile", "--yes", "--server", front.URL, "workplace")
			mu.Lock()
			defer mu.Unlock()
			if shown == nil || sent == nil || !reflect.DeepEqual(*sent, *shown) {
				t.Fatalf("the PUT sent profile_values %+v, want the previewed %+v", sent, shown)
			}
			if tt.wantErr != (err != nil) {
				t.Fatalf("profile = %v, want error %t", err, tt.wantErr)
			}
			// permissions_stale, reported as the table having moved.
			if tt.wantErr && !strings.Contains(ErrorLine(err), "the server's workplace profile changed since it was shown; nothing was changed") {
				t.Errorf("error = %v, want the stale profile report", err)
			}
			out, _, err := e.admin(t, e.operatorToken, "", "permissions", "show")
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]string{false: "profile: workplace\n", true: "profile: none stored yet\n"}[tt.wantErr]; !strings.Contains(out, want) {
				t.Errorf("show = %q, want %q", out, want)
			}
		})
	}
}
