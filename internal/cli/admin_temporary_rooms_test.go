package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// The temporary-room commands (issue #3233) against a real conchd handler:
// each is a call of the public API, and prints what the server answered.
func TestAdminTemporaryRooms(t *testing.T) {
	const disclosure = "Members who can start rooms can make them invite-only, with a chat only the people they add can read, while the room lasts.\n"
	e := newAdminEnv(t)
	for _, args := range [][]string{{"channel", "create", "hall"}, {"channel", "create", "den"}, {"channel", "settings", "hall", "--public"}} {
		if _, _, err := e.admin(t, e.operatorToken, "", args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, st := range []struct {
		name   string
		member bool // run by a member, not the owner
		args   []string
		want   string
		// code and line are a refusal's code and the command's words.
		code, line string
	}{
		{name: "read", args: []string{"temporary-rooms", "settings"}, want: "temporary rooms: off\ngrace: 60 seconds\n" + disclosure},
		{name: "enable", args: []string{"temporary-rooms", "settings", "--enable"}, want: "temporary rooms: on\ngrace: 60 seconds\n" + disclosure},
		{name: "grace alone leaves the switch", args: []string{"temporary-rooms", "settings", "--grace", "120"}, want: "temporary rooms: on\ngrace: 120 seconds\n" + disclosure},
		{name: "disable", args: []string{"temporary-rooms", "settings", "--disable"}, want: "temporary rooms: off\ngrace: 120 seconds\n" + disclosure},
		{name: "json", args: []string{"temporary-rooms", "settings", "--json"}, want: `{"enabled":false,"grace_seconds":120,"available":true,"rooms_open":0}`},
		{name: "a member reads", member: true, args: []string{"temporary-rooms", "settings"}, code: "forbidden", line: operatorOnly},
		{name: "a member writes", member: true, args: []string{"temporary-rooms", "settings", "--enable"}, code: "forbidden", line: operatorOnly},
		{name: "a limit", args: []string{"permissions", "limits", "set", "temporary_rooms_at_once", "4"}, want: "temporary_rooms_at_once: 4 (effective 4, ceiling 20;"},
		{name: "a limit above its ceiling", args: []string{"permissions", "limits", "set", "temporary_room_max_capacity", "26"}, code: schema.ErrorCodeLimitAboveCeiling},
		{name: "mark a lobby", args: []string{"channel", "settings", "hall", "--lobby", "on"}, want: "channel hall is now a lobby: temporary rooms start from it when they are on\n"},
		{name: "a template", args: []string{"channel", "settings", "hall", "--room-name", "{owner}'s room", "--room-capacity", "8", "--room-access", "invite_only"},
			want: "channel hall room template: name \"{owner}'s room\" capacity 8 access invite_only\n"},
		{name: "over the capacity limit", args: []string{"channel", "settings", "hall", "--room-capacity", "26"}, code: schema.ErrorCodeTemporaryRoomQuota, line: "over the temporary_room_max_capacity limit"},
		{name: "no template", args: []string{"channel", "settings", "hall", "--no-room-template"}, want: "channel hall has no room template\n"},
		{name: "a private channel", args: []string{"channel", "settings", "den", "--lobby", "on"}, code: schema.ErrorCodeTemporaryRoomNotAllowed, line: "only a public channel"},
		{name: "a member marks", member: true, args: []string{"channel", "settings", "hall", "--lobby", "off"}, code: "forbidden", line: operatorOnly},
		{name: "unmark", args: []string{"channel", "settings", "hall", "--lobby", "off"}, want: "channel hall is not a lobby\n"},
	} {
		t.Run(st.name, func(t *testing.T) {
			token := e.operatorToken
			if st.member {
				token = e.memberToken
			}
			stdout, _, err := e.admin(t, token, "", st.args...)
			if st.code != "" {
				if !IsServerCode(err, st.code) || !strings.Contains(err.Error(), st.line) {
					t.Fatalf("error = %v, want the server's %s in the words %q", err, st.code, st.line)
				}
				if stdout != "" {
					t.Errorf("a refused command printed %q", stdout)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// A want without its newline is the start of the line; JSON is
			// compared without its layout.
			got := stdout
			if strings.HasPrefix(st.want, "{") {
				got = strings.Join(strings.Fields(stdout), "") + "\n"
			}
			if got != st.want && (strings.HasSuffix(st.want, "\n") || !strings.HasPrefix(got, st.want)) {
				t.Errorf("stdout = %q, want %q", stdout, st.want)
			}
		})
	}
}

// A mistaken flag is caught before anything is sent.
func TestAdminTemporaryRoomsUsageErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"on and off", []string{"temporary-rooms", "settings", "--enable", "--disable"}, "--enable or --disable, not both"},
		{"grace in words", []string{"temporary-rooms", "settings", "--grace", "1m"}, "--grace must be a whole number of seconds"},
		{"grace of 0", []string{"temporary-rooms", "settings", "--grace", "0"}, "grace_seconds"},
		{"grace over the ceiling", []string{"temporary-rooms", "settings", "--grace", "601"}, "grace_seconds"},
		{"lobby needs on or off", []string{"channel", "settings", "hall", "--lobby", "yes"}, "--lobby must be on or off"},
		{"a template and none", []string{"channel", "settings", "hall", "--room-capacity", "4", "--no-room-template"}, "not both"},
		{"capacity in words", []string{"channel", "settings", "hall", "--room-capacity", "four"}, "--room-capacity must be a whole number"},
		{"an unknown access", []string{"channel", "settings", "hall", "--room-access", "public"}, "must be one of: member_visible, invite_only"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			var requests atomic.Int32
			fake := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
			defer fake.Close()
			_, _, err := runCLI(t, "", append(append([]string{"admin"}, tt.args...), "--server", fake.URL)...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			if requests.Load() != 0 {
				t.Errorf("%d requests were sent, want none", requests.Load())
			}
		})
	}
}

// How many rooms are open is told to whoever may switch them off (issue #3258):
// the settings and the permission audit both say the number in the browser's
// words, and only when it is above 0. A server from before temporary rooms does
// not say that it has them, and the settings say that they do nothing there.
func TestAdminTemporaryRoomsOpen(t *testing.T) {
	three, one, none := int64(3), int64(1), int64(0)
	for _, tt := range []struct {
		name string
		open *int64
		line string // "" for no line
		old  bool   // a server from before temporary rooms
	}{
		{name: "three", open: &three, line: "3 temporary rooms are open\n"},
		{name: "one", open: &one, line: "1 temporary room is open\n"},
		{name: "none", open: &none},
		{name: "not told"},
		{name: "an older server", old: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body any
				switch r.URL.Path {
				case "/v1/temporary-rooms/settings":
					body = schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 60, Available: !tt.old, RoomsOpen: tt.open}
				case "/v1/audit/permissions":
					body = schema.PermissionAuditPageV1{Category: schema.PermissionAuditTemporaryRooms, Events: []schema.AuditEventV1{},
						Activity: &schema.PermissionAuditActivityV1{TemporaryRoomsOpen: tt.open}}
				default:
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(body); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			said := tt.line
			if tt.old {
				said = "not available on this server yet: these settings count once a later release adds temporary rooms\n"
			}
			for args, want := range map[string]string{
				"admin temporary-rooms settings":                     "temporary rooms: on\ngrace: 60 seconds\n" + said + temporaryRoomDisclosure + "\n",
				"admin audit permissions --category temporary_rooms": "no temporary_rooms rows\nmembers created 0 channel(s) in the last 7 days\n" + tt.line,
			} {
				out, _, err := runCLI(t, "", append(strings.Fields(args), "--server", srv.URL)...)
				if err != nil {
					t.Fatalf("%s: %v", args, err)
				}
				if out != want {
					t.Errorf("%s = %q, want %q", args, out, want)
				}
			}
		})
	}
}
