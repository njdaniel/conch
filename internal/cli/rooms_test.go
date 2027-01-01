package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// `conch rooms …` (issues #3234 to #3237) against a server that answers as conchd does:
// what each command sends, and what it prints.
func TestRoomsCommands(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		room := schema.ChannelV0{ID: 7, Name: "den", CreatedAt: time.Now(), Visibility: schema.ChannelPublic, Temporary: true, LobbyID: 1, RoomOwnerID: 2, Capacity: 8}
		var answer any
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/directory/channels":
			answer = schema.ChannelDirectoryResponseV1{Channels: []schema.ChannelListingV1{
				{ID: 1, Name: "lounge", CreatedAt: schema.NewTimestamp(time.Now()), Visibility: schema.ChannelPublic, Joined: true},
				{ID: 7, Name: "den", CreatedAt: schema.NewTimestamp(time.Now()), Visibility: schema.ChannelPublic, Joined: true}}}
		case "POST /v1/channels/lounge/temporary-rooms":
			asked = append(asked, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
			room.Visibility = schema.ChannelPrivate
			w.WriteHeader(http.StatusCreated)
			answer = schema.CreateChannelResponseV1{Channel: room}
		case "PUT /v1/temporary-rooms/7":
			asked = append(asked, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
			answer = schema.ChannelSettingsResponseV1{Channel: room}
		case "POST /v1/temporary-rooms/7/join":
			asked = append(asked, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
			answer = schema.JoinChannelResponseV1{Channel: room, Member: schema.ChannelMemberV1{PrincipalID: 2, Name: "bob", CreatedAt: schema.NewTimestamp(time.Now())}}
		case "GET /v1/channels/den/bans":
			asked = append(asked, r.Method+" "+r.URL.Path)
			answer = schema.ListChannelBansResponseV1{Bans: []schema.ChannelBanV1{{PrincipalID: 9, Name: "mal", CreatedBy: 2, CreatedAt: schema.NewTimestamp(time.Unix(0, 0).UTC())}}}
		case "PUT /v1/channels/den/members/9", "DELETE /v1/channels/den/members/9", "PUT /v1/channels/den/bans/9", "DELETE /v1/channels/den/bans/9":
			asked = append(asked, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
			return
		case "PUT /v1/temporary-rooms/7/owner", "PUT /v1/temporary-rooms/12/owner":
			asked = append(asked, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
			w.WriteHeader(http.StatusNoContent)
			return
		case "DELETE /v1/temporary-rooms/7", "DELETE /v1/temporary-rooms/12":
			asked = append(asked, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
			w.WriteHeader(http.StatusNoContent)
			return
		case "GET /v1/temporary-rooms/12/messages":
			asked = append(asked, r.Method+" "+r.URL.String()+" ")
			answer = schema.ListMessagesResponseV2{Messages: []schema.MessageV2{{ID: 3, ChannelID: 12, AuthorID: 2, Body: "hello", CreatedAt: schema.NewTimestamp(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))}}, NextAfter: 3}
		default:
			w.WriteHeader(http.StatusNotFound)
			answer = schema.Error{Code: "channel_not_found", Message: "channel not found"}
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	t.Setenv("CONCH_TOKEN", "conch_test")
	const created, changed = "started room den (id 7): invite only, up to 8 people\n", "room den (id 7): anyone in the community may join, up to 8 people\n"
	for _, tt := range []struct {
		name string
		args []string
		sent string
		want string
		line string // of a refusal
	}{
		{name: "nothing named", args: []string{"create", "lounge"}, sent: `POST /v1/channels/lounge/temporary-rooms {}`, want: created},
		{name: "everything named, flags after", args: []string{"create", "lounge", "--name", "den", "--invite-only", "--capacity", "8"},
			sent: `POST /v1/channels/lounge/temporary-rooms {"name":"den","access":"invite_only","capacity":8}`, want: created},
		{name: "set both, flags before", args: []string{"set", "--name", "loft", "--capacity", "4", "den"}, sent: `PUT /v1/temporary-rooms/7 {"name":"loft","capacity":4}`, want: changed},
		{name: "set the capacity", args: []string{"set", "den", "--capacity=4"}, sent: `PUT /v1/temporary-rooms/7 {"capacity":4}`, want: changed},
		{name: "join", args: []string{"join", "den"}, sent: `POST /v1/temporary-rooms/7/join {}`, want: "you are in room den\n"},
		{name: "join, confirmed", args: []string{"join", "--confirm", "den"}, sent: `POST /v1/temporary-rooms/7/join {"confirm_operator_standing":true}`, want: "you are in room den\n"},
		{name: "add", args: []string{"add", "den", "9"}, sent: `PUT /v1/channels/den/members/9`, want: "principal 9 is in room den\n"},
		{name: "remove", args: []string{"remove", "den", "9"}, sent: `DELETE /v1/channels/den/members/9`, want: "principal 9 is out of room den; they may join again while anyone may\n"},
		{name: "ban", args: []string{"ban", "den", "9"}, sent: `PUT /v1/channels/den/bans/9`, want: "principal 9 is out of room den and may not come back; its lobby is unaffected\n"},
		{name: "unban", args: []string{"unban", "den", "9"}, sent: `DELETE /v1/channels/den/bans/9`, want: "principal 9 is not banned from room den; they are not put back in\n"},
		{name: "bans", args: []string{"bans", "den"}, sent: `GET /v1/channels/den/bans`, want: "9 mal banned-by 2 at 1970-01-01T00:00:00Z\n"},
		{name: "open it", args: []string{"access", "den", "member-visible"}, sent: `PUT /v1/temporary-rooms/7 {"access":"member_visible"}`, want: changed},
		{name: "close it to others", args: []string{"access", "den", "invite-only"}, sent: `PUT /v1/temporary-rooms/7 {"access":"invite_only"}`, want: changed},
		{name: "join a room not in the list", args: []string{"join", "attic"}, line: "it is invite-only: its owner must add you"},
		{name: "add to a room the caller is not in", args: []string{"add", "attic", "9"}, line: "no such temporary room, or you are not in it"},
		{name: "pass it on by name", args: []string{"owner", "den", "9"}, sent: `PUT /v1/temporary-rooms/7/owner {"principal_id":9}`, want: "principal 9 owns room den\n"},
		{name: "pass it on by id", args: []string{"owner", "12", "9"}, sent: `PUT /v1/temporary-rooms/12/owner {"principal_id":9}`, want: "principal 9 owns room 12\n"},
		{name: "pass on a room not in the list", args: []string{"owner", "attic", "9"}, line: "is named by its id"},
		{name: "end by name", args: []string{"end", "den"}, sent: `DELETE /v1/temporary-rooms/7 `, want: "ended room den\n"},
		{name: "end by id", args: []string{"end", "12"}, sent: `DELETE /v1/temporary-rooms/12 `, want: "ended room 12\n"},
		{name: "end a room not in the list", args: []string{"end", "attic"}, line: "is ended by its id"},
		{name: "end an id that is none", args: []string{"end", "99"}, line: "no such temporary room"},
		{name: "read a closed room", args: []string{"messages", "12", "--after", "2", "--limit", "1"}, sent: `GET /v1/temporary-rooms/12/messages?after=2&limit=1 `, want: "2026-12-01T10:00:00Z 2 hello\n"},
		{name: "read a room that is none", args: []string{"messages", "99"}, line: "name a closed one by its id"},
		{name: "a room not in the list", args: []string{"set", "attic", "--capacity", "4"}, line: "no such temporary room, or you are not in it"},
		{name: "no such lobby", args: []string{"create", "nowhere"}, line: "a temporary room starts from a lobby you are in"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			asked = nil
			stdout, _, err := runCLI(t, "", append(append([]string{"rooms"}, tt.args...), "--server", srv.URL)...)
			if tt.line != "" {
				if err == nil || !strings.Contains(err.Error(), tt.line) || stdout != "" || len(asked) != 0 {
					t.Errorf("err %v, stdout %q, sent %q; want the line %q alone", err, stdout, asked, tt.line)
				}
				return
			}
			if err != nil || stdout != tt.want || fmt.Sprint(asked) != "["+tt.sent+"]" {
				t.Errorf("err %v\nstdout %q, want %q\nsent %q, want %q", err, stdout, tt.want, asked, tt.sent)
			}
		})
	}
	t.Run("json", func(t *testing.T) {
		stdout, _, err := runCLI(t, "", "rooms", "create", "--json", "--server", srv.URL, "lounge")
		var got schema.CreateChannelResponseV1
		if err != nil || json.Unmarshal([]byte(stdout), &got) != nil || got.Channel.ID != 7 || got.Channel.Capacity != 8 {
			t.Errorf("stdout = %q, %v", stdout, err)
		}
	})
}

// TestRoomsUsage: a mistake is said before anything is sent.
func TestRoomsUsage(t *testing.T) {
	t.Setenv("CONCH_TOKEN", "conch_test")
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"no verb", nil, "rooms requires a subcommand"},
		{"another verb", []string{"close", "den"}, "unknown rooms subcommand"},
		{"no lobby", []string{"create"}, "expected <lobby>"},
		{"two lobbies", []string{"create", "a", "b"}, "expected <lobby>"},
		{"no room", []string{"set", "--capacity", "3"}, "expected <room>"},
		{"nothing to set", []string{"set", "den"}, "changes no temporary room setting"},
		{"an empty name", []string{"set", "den", "--name", ""}, "--name is empty"},
		{"a capacity in words", []string{"create", "a", "--capacity", "ten"}, "--capacity must be a whole number"},
		{"a capacity of none", []string{"create", "a", "--capacity", "0"}, "capacity"},
		{"no person", []string{"add", "den"}, "expected <room> <principal-id>"},
		{"a person by name", []string{"ban", "den", "mal"}, "must be a positive integer"},
		{"nobody to own it", []string{"owner", "den"}, "expected <room> <principal-id>"},
		{"an owner by name", []string{"owner", "den", "ada"}, "must be a positive integer"},
		{"no access", []string{"access", "den"}, "expected <room> <member-visible|invite-only>"},
		{"another access", []string{"access", "den", "public"}, "expected member-visible or invite-only"},
		{"json where there is none", []string{"add", "den", "9", "--json"}, "json"},
		{"no room to end", []string{"end"}, "expected <room or id>"},
		{"no room to read", []string{"messages"}, "expected <room id>"},
		{"a closed room by name", []string{"messages", "den"}, "must be a number"},
		{"too many messages", []string{"messages", "7", "--limit", "101"}, "--limit from 1 to 100"},
		{"invite-only is no change", []string{"set", "den", "--invite-only"}, "invite-only"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Port 1 answers nobody: a request would be another error.
			t.Setenv("CONCH_SERVER", "http://127.0.0.1:1")
			if _, _, err := runCLI(t, "", append([]string{"rooms"}, tt.args...)...); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestRoomsWithoutLiveKit: a server that makes rooms and has no voice starts
// none, and the command says why.
func TestRoomsWithoutLiveKit(t *testing.T) {
	isolateConfig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(schema.Error{Code: schema.ErrorCodeVoiceNotConfigured, Message: "voice is not configured on this server"})
	}))
	defer srv.Close()
	stdout, _, err := runCLI(t, "", "rooms", "create", "--server", srv.URL, "hall")
	if !IsServerCode(err, schema.ErrorCodeVoiceNotConfigured) || !strings.Contains(err.Error(), "voice is not configured on this server, and a temporary room needs it") || stdout != "" {
		t.Errorf("create = %q, %v", stdout, err)
	}
}

// makeRoom makes a room of owner's from the lobby hall beside the running
// server, which makes none yet (temporaryRoomCreationReady in
// internal/server). The pull request that lifts that makes them with `conch
// rooms create`.
func (e *adminEnv) makeRoom(t *testing.T, owner int64, req schema.CreateTemporaryRoomRequestV1) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.CreateTemporaryRoom(ctx, owner, "hall", true, req, time.Now()); err != nil {
		t.Fatalf("make a room: %v", err)
	}
}

// newVoiceAdminEnv is newAdminEnv on a server with a LiveKit that has nobody in
// any room.
func newVoiceAdminEnv(t *testing.T) *adminEnv {
	t.Helper()
	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(lk.Close)
	voice, err := livekit.ParseConfig("wss://livekit.example.test", lk.URL, "key", strings.Repeat("s", 40))
	if err != nil {
		t.Fatal(err)
	}
	return newAdminEnvWith(t, server.Config{LiveKit: voice})
}

// TestCloseEveryRoom: what the manual says to do before going back to an older
// conchd. The list shows an operator the open rooms, somebody else's
// invite-only one too, and switching the feature off ends them all.
func TestCloseEveryRoom(t *testing.T) {
	e := newVoiceAdminEnv(t)
	for _, args := range [][]string{{"channel", "create", "hall"}, {"channel", "settings", "hall", "--public", "--lobby", "on"}, {"temporary-rooms", "settings", "--enable"},
		{"permissions", "set", "create_temporary_rooms", "--members", "on"}, {"member", "add", "hall", strconv.FormatInt(e.memberID, 10)}} {
		if _, _, err := e.admin(t, e.operatorToken, "", args...); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
	}
	e.makeRoom(t, e.memberID, schema.CreateTemporaryRoomRequestV1{Name: "den", Access: schema.TemporaryRoomInviteOnly})
	e.makeRoom(t, e.operatorID, schema.CreateTemporaryRoomRequestV1{Name: "loft"})
	open := func() []string {
		t.Helper()
		stdout, _, err := e.cli(t, e.operatorToken, "channels", "list", "--all", "--json")
		if err != nil {
			t.Fatal(err)
		}
		var list schema.ChannelDirectoryResponseV1
		if err := json.Unmarshal([]byte(stdout), &list); err != nil {
			t.Fatalf("%v in %q", err, stdout)
		}
		names := []string{}
		for _, ch := range list.Channels {
			if ch.Temporary && ch.ArchivedAt == nil {
				names = append(names, ch.Name)
			}
		}
		slices.Sort(names)
		return names
	}
	if got := open(); !slices.Equal(got, []string{"den", "loft"}) {
		t.Fatalf("open rooms = %q", got)
	}
	if _, _, err := e.admin(t, e.operatorToken, "", "temporary-rooms", "settings", "--disable"); err != nil {
		t.Fatal(err)
	}
	if got := open(); len(got) != 0 {
		t.Errorf("open rooms after --disable = %q", got)
	}
}

// TestRoomsAgainstConchd: the commands on the real server. It makes no room yet
// (temporaryRoomCreationReady in internal/server), so the creation is refused
// with everything else in place. A room that is there is changed and ended, and
// the server's refusals are said in the commands' words. Its LiveKit has nobody
// in any room, so nobody can be made a room's owner.
func TestRoomsAgainstConchd(t *testing.T) {
	e := newVoiceAdminEnv(t)
	for _, args := range [][]string{{"channel", "create", "hall"}, {"channel", "settings", "hall", "--public", "--lobby", "on"}} {
		if _, _, err := e.admin(t, e.operatorToken, "", args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := e.admin(t, e.operatorToken, "", "temporary-rooms", "settings", "--enable"); err != nil {
		t.Fatal(err)
	}
	three := int64(3)
	e.makeRoom(t, e.operatorID, schema.CreateTemporaryRoomRequestV1{Name: "den", Capacity: &three})
	for _, step := range []struct {
		args []string
		says string
	}{
		{[]string{"rooms", "set", "den", "--name", "loft"}, "room loft (id "},
		{[]string{"rooms", "access", "loft", "invite-only"}, "invite only, up to 3 people"},
	} {
		if stdout, _, err := e.cli(t, e.operatorToken, step.args...); err != nil || !strings.Contains(stdout, step.says) {
			t.Fatalf("%q = %q, %v; want %q", step.args, stdout, err, step.says)
		}
	}
	for _, tt := range []struct {
		name string
		args []string
		code string
		line string
	}{
		{"create", []string{"rooms", "create", "hall"}, schema.ErrorCodeTemporaryRoomsOff, "its version cannot make them yet"},
		{"an owner nobody sees in the room", []string{"rooms", "owner", "loft", "2"}, schema.ErrorCodeTemporaryRoomNotAllowed, "this person cannot own the room now"},
		{"an owner of a channel that is no room", []string{"rooms", "owner", "hall", "2"}, "channel_not_found", "no such temporary room"},
		{"join a channel that is no room", []string{"rooms", "join", "hall"}, "channel_not_found", "no such temporary room"},
		{"end a channel that is no room", []string{"rooms", "end", "hall"}, "channel_not_found", "no such temporary room"},
		{"read a channel that is no room", []string{"rooms", "messages", "1"}, "channel_not_found", "no such temporary room"},
		{"set a channel that is no room", []string{"rooms", "set", "hall", "--capacity", "4"}, "channel_not_found", "no such temporary room"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stdout, _, err := e.cli(t, e.operatorToken, tt.args...)
			if !IsServerCode(err, tt.code) || !strings.Contains(err.Error(), tt.line) || stdout != "" {
				t.Errorf("err = %v, stdout %q; want the server's %s in the words %q", err, stdout, tt.code, tt.line)
			}
		})
	}
	if stdout, _, err := e.cli(t, e.operatorToken, "rooms", "end", "loft"); err != nil || stdout != "ended room loft\n" {
		t.Errorf("end = %q, %v", stdout, err)
	}
}
