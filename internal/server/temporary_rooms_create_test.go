package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3234 (Permissions V2 B3e): the routes that make and change a
// temporary room, and everything its owner is refused over REST.

// roomRouteFixture is a channelV1Fixture on a server that makes rooms, as one
// will once temporaryRoomCreationReady is removed: the feature is on,
// town-square is a lobby (member-1 and carol are in it, member-2 manages it,
// operator-1 is in it), and members hold create_temporary_rooms.
type roomRouteFixture struct {
	*channelV1Fixture
	carol    store.Principal
	carolTok string
}

func newRoomRouteFixture(t *testing.T) *roomRouteFixture {
	t.Helper()
	f := &roomRouteFixture{channelV1Fixture: newChannelV1Fixture(t)}
	f.srv.makesRooms = true
	openForRooms(t, f.authFixture, f.pubJoined)
	ctx := context.Background()
	var err error
	if f.carol, err = f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "carol"); err != nil {
		t.Fatal(err)
	}
	_, f.carolTok = mustCredential(t, f.authFixture, f.carol.ID, nil)
	for _, p := range []store.Principal{f.carol, f.op, f.root} {
		if _, err := f.srv.store.AddChannelMember(ctx, "system", f.pubJoined.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// openForRooms turns the feature on, marks ch as a lobby and gives members
// create_temporary_rooms, as the owner. A room needs voice, so a server without
// LiveKit gets one that answers.
func openForRooms(t *testing.T, f *authFixture, ch store.Channel) {
	t.Helper()
	if f.srv.lk == nil {
		lk, err := livekit.New(voiceConfig(t, newScriptedLiveKit(t).URL))
		if err != nil {
			t.Fatal(err)
		}
		f.srv.lk = lk
	}
	ctx := context.Background()
	owner := principalActorOf(f.root.ID)
	yes := true
	if _, err := f.srv.store.PutTemporaryRoomSettings(ctx, owner, f.root.ID, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &yes}, time.Now()); err != nil {
		t.Fatal(err)
	}
	public := schema.ChannelPublic
	if _, err := f.srv.store.ChannelSettings(ctx, owner, f.root.ID, ch.ID, store.ChannelSettingsChange{Visibility: &public, TemporaryRoomLobby: &yes}, time.Now()); err != nil {
		t.Fatal(err)
	}
	letMembersMakeRooms(t, f, true)
}

// letMembersMakeRooms sets the member role's cell of create_temporary_rooms,
// as the owner.
func letMembersMakeRooms(t *testing.T, f *authFixture, granted bool) {
	t.Helper()
	ctx := context.Background()
	doc, err := f.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.PutPermissions(ctx, principalActorOf(f.root.ID), f.root.ID, schema.PutPermissionsRequestV1{
		Revision: doc.Revision, Changes: []schema.PermissionChangeV1{{Permission: schema.PermCreateTemporaryRooms, Role: schema.PermissionRoleMember, Granted: granted}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func createRoomPath(lobby string) string { return "/v1/channels/" + lobby + "/temporary-rooms" }

func putRoomPath(id int64) string { return fmt.Sprintf("/v1/temporary-rooms/%d", id) }

// startRoom starts a room over REST as tok and puts the others in it as a
// joiner's row would be written.
func startRoom(t *testing.T, f *authFixture, tok, lobby, body string, others ...store.Principal) schema.ChannelV0 {
	t.Helper()
	rec := f.do(t, http.MethodPost, createRoomPath(lobby), tok, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create room = %d %s", rec.Code, rec.Body)
	}
	room := decodeBody[schema.CreateChannelResponseV1](t, rec).Channel
	for _, p := range others {
		if _, err := f.srv.store.AddChannelMember(context.Background(), "system", room.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	return room
}

// TestCreateTemporaryRoomRoute: every refusal of the route and its code, and
// that each of them makes no channel; then the answer of a creation.
func TestCreateTemporaryRoomRoute(t *testing.T) {
	member := func(f *roomRouteFixture) string { return f.memberTok }
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, f *roomRouteFixture)
		token func(f *roomRouteFixture) string // member-1 when nil
		lobby string                           // town-square when ""
		body  string                           // {} when ""

		status     int
		code       string
		permission schema.Permission
		says       string // part of the message
	}{
		{name: "this version makes no room", setup: func(_ *testing.T, f *roomRouteFixture) { f.srv.makesRooms = temporaryRoomCreationReady },
			status: 409, code: schema.ErrorCodeTemporaryRoomsOff, says: "this version"},
		{name: "this version makes no room for the owner", setup: func(_ *testing.T, f *roomRouteFixture) { f.srv.makesRooms = temporaryRoomCreationReady },
			token: func(f *roomRouteFixture) string { return f.rootTok }, status: 409, code: schema.ErrorCodeTemporaryRoomsOff},
		{name: "the feature is off", setup: func(t *testing.T, f *roomRouteFixture) {
			no := false
			if _, err := f.srv.store.PutTemporaryRoomSettings(context.Background(), principalActorOf(f.root.ID), f.root.ID, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &no}, time.Now()); err != nil {
				t.Fatal(err)
			}
		}, status: 409, code: schema.ErrorCodeTemporaryRoomsOff, says: "off in this community"},
		{name: "no credential", token: func(*roomRouteFixture) string { return "" }, status: 401, code: "unauthenticated"},
		{name: "an agent", token: func(f *roomRouteFixture) string { return f.agTok }, status: 403, code: "forbidden"},
		{name: "a guest", token: func(f *roomRouteFixture) string { return f.guestTok }, status: 403, code: "guest_not_allowed"},
		{name: "no such channel", lobby: "nowhere", status: 404, code: "channel_not_found"},
		{name: "a private channel the caller is not in", lobby: "channel-a", status: 404, code: "channel_not_found"},
		{name: "a public channel that is no lobby", lobby: "back-porch", status: 404, code: "channel_not_found"},
		{name: "banned from the lobby", setup: func(t *testing.T, f *roomRouteFixture) {
			if _, err := f.srv.store.BanChannelMember(context.Background(), principalActorOf(f.root.ID), f.pubJoined.ID, f.member.ID, f.root.ID); err != nil {
				t.Fatal(err)
			}
		}, status: 404, code: "channel_not_found"},
		{name: "without the permission", setup: func(t *testing.T, f *roomRouteFixture) {
			letMembersMakeRooms(t, f.authFixture, false)
		}, status: 403, code: schema.ErrorCodePermissionDenied, permission: schema.PermCreateTemporaryRooms},
		{name: "the lobby's manager without the permission", setup: func(t *testing.T, f *roomRouteFixture) {
			letMembersMakeRooms(t, f.authFixture, false)
		}, token: func(f *roomRouteFixture) string { return f.member2Tok }, status: 403, code: schema.ErrorCodePermissionDenied, permission: schema.PermCreateTemporaryRooms},
		{name: "no LiveKit", setup: func(_ *testing.T, f *roomRouteFixture) { f.srv.lk = nil }, status: 503, code: schema.ErrorCodeVoiceNotConfigured},
		{name: "no LiveKit, and without the permission", setup: func(t *testing.T, f *roomRouteFixture) {
			f.srv.lk = nil
			letMembersMakeRooms(t, f.authFixture, false)
		}, status: 403, code: schema.ErrorCodePermissionDenied, permission: schema.PermCreateTemporaryRooms},
		{name: "a second room", setup: func(t *testing.T, f *roomRouteFixture) {
			startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{}`)
		}, status: 409, code: schema.ErrorCodeTemporaryRoomQuota, says: "temporary_rooms_owned_per_person"},
		{name: "too large", body: `{"capacity":26}`, status: 409, code: schema.ErrorCodeTemporaryRoomQuota, says: "temporary_room_max_capacity"},
		{name: "a taken name", body: `{"name":"back-porch"}`, status: 409, code: "channel_exists"},
		{name: "a name of spaces", body: `{"name":"  "}`, status: 400, code: "invalid_request"},
		{name: "no such access", body: `{"access":"open"}`, status: 400, code: "invalid_request"},
		{name: "a capacity of none", body: `{"capacity":0}`, status: 400, code: "invalid_request"},
		{name: "an unknown field", body: `{"room_owner_id":1}`, status: 400, code: "invalid_request"},
		{name: "null", body: `null`, status: 400, code: "invalid_request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomRouteFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			tok, lobby, body := member, tt.lobby, tt.body
			if tt.token != nil {
				tok = tt.token
			}
			if lobby == "" {
				lobby = f.pubJoined.Name
			}
			if body == "" {
				body = `{}`
			}
			before := roomCounts(t, f.authFixture)
			rec := f.do(t, http.MethodPost, createRoomPath(lobby), tok(f), body)
			assertErrorBody(t, rec, tt.status, tt.code)
			if e := decodeBody[schema.Error](t, rec); e.Permission != tt.permission || !strings.Contains(e.Message, tt.says) {
				t.Errorf("refusal = %+v, want permission %q and words %q", e, tt.permission, tt.says)
			}
			if after := roomCounts(t, f.authFixture); after != before {
				t.Errorf("a refused creation wrote: %s, before %s", after, before)
			}
		})
	}

	t.Run("made", func(t *testing.T) {
		f := newRoomRouteFixture(t)
		rec := f.do(t, http.MethodPost, createRoomPath(f.pubJoined.Name), f.memberTok, `{"name":" den ","access":"invite_only","capacity":4}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create = %d %s", rec.Code, rec.Body)
		}
		got := decodeBody[schema.CreateChannelResponseV1](t, rec)
		ch := got.Channel
		if ch.Name != "den" || !ch.Temporary || ch.LobbyID != f.pubJoined.ID || ch.RoomOwnerID != f.member.ID ||
			ch.Capacity != 4 || ch.Visibility != schema.ChannelPrivate || !ch.Manages {
			t.Errorf("answer = %+v", ch)
		}
		// Nobody else is in it, whoever they are.
		for _, tok := range []string{f.carolTok, f.member2Tok} { // a member of the lobby, and its manager
			assertErrorBody(t, f.do(t, http.MethodGet, "/v1/channels/den/members", tok, ""), http.StatusNotFound, "channel_not_found")
		}
	})
}

// roomCounts is the number of channels and memberships.
func roomCounts(t *testing.T, f *authFixture) string {
	t.Helper()
	var channels, members int
	if err := openTestDB(t, f.srv).QueryRow("SELECT (SELECT COUNT(*) FROM channels), (SELECT COUNT(*) FROM channel_members)").Scan(&channels, &members); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d channels, %d members", channels, members)
}

// TestNoRoomBeforeItCanBeClosed: a new server makes no room, whoever asks and
// whatever the settings say, with everything a room needs in place. What is
// still missing is at temporaryRoomCreationReady; the pull request that removes
// the constant deletes this test with it.
func TestNoRoomBeforeItCanBeClosed(t *testing.T) {
	if temporaryRoomCreationReady {
		t.Fatal("rooms can be made: what temporaryRoomCreationReady waits for must be there, and Nick must have decided it")
	}
	f := newAuthFixture(t, AuthRequired)
	general, err := f.srv.store.ChannelByName(context.Background(), "general")
	if err != nil {
		t.Fatal(err)
	}
	openForRooms(t, f, general)
	before := roomCounts(t, f)
	for _, tok := range []string{f.rootTok, f.aliceTok} {
		assertErrorBody(t, f.do(t, http.MethodPost, createRoomPath("general"), tok, `{}`), http.StatusConflict, schema.ErrorCodeTemporaryRoomsOff)
	}
	if after := roomCounts(t, f); after != before {
		t.Errorf("wrote %s, before %s", after, before)
	}
}

// TestNoRoomByDefault: once the server makes rooms, nobody starts one on a new
// server all the same. The feature is
// off, and once an owner switches it on and marks a lobby, a member's cell is
// still off, so members start one only after an owner says so (D-B3-7).
func TestNoRoomByDefault(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	f.srv.makesRooms = true
	before := roomCounts(t, f)
	refused := func(tok string, status int, code string) {
		t.Helper()
		assertErrorBody(t, f.do(t, http.MethodPost, createRoomPath("general"), tok, `{}`), status, code)
		if after := roomCounts(t, f); after != before {
			t.Errorf("wrote %s, before %s", after, before)
		}
	}
	for _, tok := range []string{f.rootTok, f.aliceTok} {
		refused(tok, http.StatusConflict, schema.ErrorCodeTemporaryRoomsOff)
	}
	general, err := f.srv.store.ChannelByName(context.Background(), "general")
	if err != nil {
		t.Fatal(err)
	}
	openForRooms(t, f, general)
	letMembersMakeRooms(t, f, false) // openForRooms put it on
	refused(f.aliceTok, http.StatusForbidden, schema.ErrorCodePermissionDenied)
}

// TestPutTemporaryRoomRoute: who changes a room, the codes, and the answer.
func TestPutTemporaryRoomRoute(t *testing.T) {
	owner := func(f *roomRouteFixture) string { return f.memberTok }
	for _, tt := range []struct {
		name   string
		token  func(f *roomRouteFixture) string
		id     func(f *roomRouteFixture, room int64) int64
		closed bool
		body   string
		status int
		code   string
		want   func(ch schema.ChannelV0) bool
	}{
		{name: "the owner renames", token: owner, body: `{"name":" hideout "}`, status: 200, want: func(ch schema.ChannelV0) bool { return ch.Name == "hideout" && ch.Capacity == 25 }},
		{name: "the owner sets the capacity", token: owner, body: `{"capacity":3}`, status: 200, want: func(ch schema.ChannelV0) bool { return ch.Name == "den" && ch.Capacity == 3 }},
		{name: "over the limit", token: owner, body: `{"capacity":26}`, status: 409, code: schema.ErrorCodeTemporaryRoomQuota},
		{name: "another access", token: owner, body: `{"access":"invite_only"}`, status: 200, want: func(ch schema.ChannelV0) bool { return ch.Visibility == schema.ChannelPrivate && ch.Name == "den" }},
		{name: "a taken name", token: owner, body: `{"name":"back-porch"}`, status: 409, code: "channel_exists"},
		{name: "nothing", token: owner, body: `{}`, status: 400, code: "invalid_request"},
		{name: "an unknown field", token: owner, body: `{"room_owner_id":2}`, status: 400, code: "invalid_request"},
		{name: "a closed room", token: owner, closed: true, body: `{"capacity":3}`, status: 409, code: "channel_archived"},
		{name: "a holder of manage_channels in the room", token: func(f *roomRouteFixture) string { return f.opTok }, body: `{"capacity":3}`, status: 200, want: func(ch schema.ChannelV0) bool { return ch.Capacity == 3 }},
		{name: "a member of the room", token: func(f *roomRouteFixture) string { return f.carolTok }, body: `{"capacity":3}`, status: 403, code: "forbidden"},
		{name: "the lobby's manager, not in the room", token: func(f *roomRouteFixture) string { return f.member2Tok }, body: `{"capacity":3}`, status: 404, code: "channel_not_found"},
		{name: "an agent", token: func(f *roomRouteFixture) string { return f.agTok }, body: `{"capacity":3}`, status: 403, code: "forbidden"},
		{name: "an ordinary channel, by its manager", token: func(f *roomRouteFixture) string { return f.member2Tok }, id: func(f *roomRouteFixture, _ int64) int64 { return f.pubJoined.ID }, body: `{"capacity":3}`, status: 404, code: "channel_not_found"},
		{name: "no channel", token: owner, id: func(*roomRouteFixture, int64) int64 { return 9999 }, body: `{"capacity":3}`, status: 404, code: "channel_not_found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomRouteFixture(t)
			room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.carol, f.op)
			if tt.closed {
				if _, err := openTestDB(t, f.srv).Exec("UPDATE channels SET archived_at = 5 WHERE id = ?", room.ID); err != nil {
					t.Fatal(err)
				}
			}
			id := room.ID
			if tt.id != nil {
				id = tt.id(f, room.ID)
			}
			rec := f.do(t, http.MethodPut, putRoomPath(id), tt.token(f), tt.body)
			stored, err := f.srv.store.ChannelByID(context.Background(), room.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tt.code != "" {
				assertErrorBody(t, rec, tt.status, tt.code)
				if stored.Name != "den" || stored.Capacity != 25 || stored.Visibility != schema.ChannelPublic {
					t.Errorf("a refused change wrote %+v", stored)
				}
				return
			}
			if rec.Code != tt.status {
				t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
			}
			got := decodeBody[schema.ChannelSettingsResponseV1](t, rec).Channel
			if !tt.want(got) || stored.Name != got.Name || stored.Capacity != got.Capacity {
				t.Errorf("answer %+v, stored %+v", got, stored)
			}
		})
	}
}

// TestTemporaryRoomOwnerRefusedOverREST: the acts a room's owner is refused,
// on the room, on its lobby, on a permanent channel and on the community, each
// over the route a client uses. member-1 owns den; carol owns loft, which
// member-1 is in.
func TestTemporaryRoomOwnerRefusedOverREST(t *testing.T) {
	const deny = "forbidden"
	for _, tt := range []struct {
		name, method string
		path         func(f *roomRouteFixture, den, loft schema.ChannelV0) string
		body         string
		status       int
		code         string
	}{
		{"make the room default", "PUT", settingsOf(true), `{"default":true}`, 403, deny},
		{"archive the room", "PUT", settingsOf(true), `{"archived":true}`, 403, deny},
		{"unmark the lobby", "PUT", settingsOf(false), `{"temporary_room_lobby":false}`, 403, deny},
		{"change the lobby's template", "PUT", settingsOf(false), `{"temporary_room_template":{"name_pattern":"mine"}}`, 403, deny},
		{"turn the feature off", "PUT", func(*roomRouteFixture, schema.ChannelV0, schema.ChannelV0) string { return temporaryRoomSettingsPath }, `{"enabled":false}`, 403, deny},
		{"change the quotas", "PUT", func(*roomRouteFixture, schema.ChannelV0, schema.ChannelV0) string { return "/v1/permissions" }, `{"revision":1,"changes":[],"limits":[{"limit":"temporary_rooms_owned_per_person","value":0}]}`, 403, deny},
		{"create a net", "POST", onRoom("/nets"), `{"name":"alpha"}`, 403, deny},
		{"add a member who decides", "POST", onRoom("/members"), `{"id":%carol,"can_decide":true}`, 403, deny},
		{"let a member decide", "PUT", onRoom("/members/%carol"), `{"can_decide":true}`, 403, deny},
		{"make a member a manager", "PUT", onRoom("/members/%carol"), `{"manages":true}`, 403, deny},
		{"remove a holder of manage_channels", "DELETE", onRoom("/members/%op"), "", 403, deny},
		{"remove the owner", "DELETE", onRoom("/members/%root"), "", 403, deny},
		{"ban a holder of manage_channels", "PUT", onRoom("/bans/%op"), "", 403, deny},
		{"ban the owner", "PUT", onRoom("/bans/%root"), "", 403, deny},
		{"stop the voice of a holder of manage_channels", "DELETE", onRoom("/voice/participants/%op"), "", 403, deny},
		{"stop the owner's voice", "DELETE", onRoom("/voice/participants/%root"), "", 403, deny},

		{"rename the lobby", "PUT", func(f *roomRouteFixture, _, _ schema.ChannelV0) string {
			return fmt.Sprintf("/v1/channels/%d/name", f.pubJoined.ID)
		}, `{"name":"mine"}`, 403, deny},
		{"remove a member of the lobby", "DELETE", onLobby("/members/%carol"), "", 403, deny},
		{"ban a member of the lobby", "PUT", onLobby("/bans/%carol"), "", 403, deny},
		{"stop a voice in the lobby", "DELETE", onLobby("/voice/participants/%carol"), "", 403, deny},
		{"read the lobby's bans", "GET", onLobby("/bans"), "", 403, deny},

		{"change another room", "PUT", func(_ *roomRouteFixture, _, loft schema.ChannelV0) string { return putRoomPath(loft.ID) }, `{"capacity":2}`, 403, deny},
		{"remove a member of another room", "DELETE", onLoft("/members/%carol"), "", 403, deny},
		{"ban a member of another room", "PUT", onLoft("/bans/%carol"), "", 403, deny},
		{"stop a voice in another room", "DELETE", onLoft("/voice/participants/%carol"), "", 403, deny},
		{"remove a member of a permanent channel", "DELETE", func(*roomRouteFixture, schema.ChannelV0, schema.ChannelV0) string {
			return "/v1/channels/channel-b/members/%op"
		}, "", 403, deny},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomRouteFixture(t)
			den := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.carol, f.op, f.root)
			loft := startRoom(t, f.authFixture, f.carolTok, f.pubJoined.Name, `{"name":"loft"}`, f.member)
			fill := strings.NewReplacer("%carol", itoa(f.carol.ID), "%op", itoa(f.op.ID), "%root", itoa(f.root.ID))
			before := roomCounts(t, f.authFixture)
			rec := f.do(t, tt.method, fill.Replace(tt.path(f, den, loft)), f.memberTok, fill.Replace(tt.body))
			assertErrorBody(t, rec, tt.status, tt.code)
			if after := roomCounts(t, f.authFixture); after != before {
				t.Errorf("a refused act wrote: %s, before %s", after, before)
			}
		})
	}
	// The same acts the owner may do in their own room, so that the table
	// above is not refused for some other reason.
	t.Run("may remove, ban and stop a plain member", func(t *testing.T) {
		for _, path := range []struct{ method, path string }{
			{"DELETE", "/v1/channels/den/voice/participants/%d"}, {"DELETE", "/v1/channels/den/members/%d"}, {"PUT", "/v1/channels/den/bans/%d"},
		} {
			f := newRoomRouteFixture(t)
			startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.carol)
			if rec := f.do(t, path.method, fmt.Sprintf(path.path, f.carol.ID), f.memberTok, ""); rec.Code/100 != 2 {
				t.Errorf("%s %s = %d %s", path.method, path.path, rec.Code, rec.Body)
			}
		}
	})
}

type roomPathFunc = func(f *roomRouteFixture, den, loft schema.ChannelV0) string

func onRoom(rest string) roomPathFunc {
	return func(_ *roomRouteFixture, den, _ schema.ChannelV0) string { return "/v1/channels/" + den.Name + rest }
}

func onLoft(rest string) roomPathFunc {
	return func(_ *roomRouteFixture, _, loft schema.ChannelV0) string { return "/v1/channels/" + loft.Name + rest }
}

func onLobby(rest string) roomPathFunc {
	return func(f *roomRouteFixture, _, _ schema.ChannelV0) string {
		return "/v1/channels/" + f.pubJoined.Name + rest
	}
}

func settingsOf(room bool) roomPathFunc {
	return func(f *roomRouteFixture, den, _ schema.ChannelV0) string {
		id := f.pubJoined.ID
		if room {
			id = den.ID
		}
		return fmt.Sprintf("/v1/channels/%d/settings", id)
	}
}

// TestNobodyDecidesInATemporaryRoomOverREST: the community's owner is refused
// too, with the code that says why, and a plain add decides nothing.
func TestNobodyDecidesInATemporaryRoomOverREST(t *testing.T) {
	f := newRoomRouteFixture(t)
	startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.root)
	one := fmt.Sprintf("/v1/channels/den/members/%d", f.carol.ID)
	for _, rq := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/channels/den/members", fmt.Sprintf(`{"id":%d,"can_decide":true}`, f.carol.ID)},
		{http.MethodPut, one, `{"can_decide":true}`},
		{http.MethodPut, one, `{"manages":true}`},
	} {
		assertErrorBody(t, f.do(t, rq.method, rq.path, f.rootTok, rq.body), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
	}
	if rec := f.do(t, http.MethodPost, "/v1/channels/den/members", f.rootTok, fmt.Sprintf(`{"id":%d}`, f.carol.ID)); rec.Code/100 != 2 {
		t.Fatalf("a plain add = %d %s", rec.Code, rec.Body)
	}
	members := decodeBody[schema.ListChannelMembersResponseV1](t, f.do(t, http.MethodGet, "/v1/channels/den/members", f.rootTok, ""))
	for _, m := range members.Members {
		if (m.CanDecide != nil && *m.CanDecide) || m.Manages == nil || *m.Manages != (m.PrincipalID == f.member.ID) {
			t.Errorf("member %+v: want nobody to decide, and the room's owner alone to manage", m)
		}
	}
	if len(members.Members) != 3 {
		t.Errorf("%d members, want 3", len(members.Members))
	}
}

// TestLobbyManagerOverREST: a manager of the lobby who is not in the room stops
// a voice there, and on every other route the room answers them as one that
// does not exist. Someone who manages another channel gets that answer
// everywhere.
func TestLobbyManagerOverREST(t *testing.T) {
	f := newRoomRouteFixture(t)
	startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den","access":"invite_only"}`, f.carol, f.op)
	kick := func(tok, room string, id int64) *httptest.ResponseRecorder {
		return f.do(t, http.MethodDelete, fmt.Sprintf("/v1/channels/%s/voice/participants/%d", room, id), tok, "")
	}
	if rec := kick(f.member2Tok, "den", f.carol.ID); rec.Code != http.StatusNoContent {
		t.Errorf("a lobby manager stops carol = %d %s, want 204", rec.Code, rec.Body)
	}
	assertErrorBody(t, kick(f.member2Tok, "den", f.op.ID), http.StatusForbidden, "forbidden")
	none := func(method, path, tok, body string) {
		t.Helper()
		real := f.do(t, method, strings.Replace(path, "{room}", "den", 1), tok, body)
		ghost := f.do(t, method, strings.Replace(path, "{room}", "never-made", 1), tok, body)
		if real.Code != http.StatusNotFound || real.Code != ghost.Code || real.Body.String() != ghost.Body.String() {
			t.Errorf("%s %s = %d %s, and for no room %d %s; want the same 404", method, path, real.Code, real.Body, ghost.Code, ghost.Body)
		}
	}
	carol := itoa(f.carol.ID)
	none("GET", "/v2/channels/{room}/messages", f.member2Tok, "")
	none("GET", "/v1/channels/{room}/members", f.member2Tok, "")
	none("DELETE", "/v1/channels/{room}/members/"+carol, f.member2Tok, "")
	none("PUT", "/v1/channels/{room}/bans/"+carol, f.member2Tok, "")
	none("DELETE", "/v1/channels/{room}/voice/share", f.member2Tok, "")

	// carol's standing in a channel that is not the room's lobby is none.
	yes := true
	if _, err := f.srv.store.PutChannelMember(context.Background(), "system", f.pubOther.ID, f.carol.ID, 0, nil, &yes); err != nil {
		t.Fatal(err)
	}
	assertErrorBody(t, kick(f.carolTok, "den", f.member.ID), http.StatusForbidden, "forbidden")
	if _, err := f.srv.store.RemoveChannelMember(context.Background(), "system", mustRoomID(t, f, "den"), f.carol.ID); err != nil {
		t.Fatal(err)
	}
	none("DELETE", "/v1/channels/{room}/voice/participants/"+itoa(f.member.ID), f.carolTok, "")
	// Nor is the lobby's manager one in an ordinary channel.
	none("DELETE", "/v1/channels/channel-b/voice/participants/"+carol+"?{room}", f.member2Tok, "")
}

func mustRoomID(t *testing.T, f *roomRouteFixture, name string) int64 {
	t.Helper()
	ch, err := f.srv.store.ChannelByName(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return ch.ID
}

// TestTemporaryRoomMessages: message removal in a room by its owner and by a
// holder of manage_channels in it, an author's own edit and delete, and who is
// refused each. A closed room has no member, so all three find no channel in
// it (issue #3236). The versions of an edited message stay refused (issue
// #3232).
func TestTemporaryRoomMessages(t *testing.T) {
	const remove, edit, own = "remove", "edit", "own"
	for _, tt := range []struct {
		name   string
		token  func(f *roomRouteFixture) string
		act    string
		closed bool
		status int
		code   string
	}{
		{name: "the room's owner removes carol's", token: func(f *roomRouteFixture) string { return f.memberTok }, act: remove, status: 204},
		{name: "an operator in the room removes it", token: func(f *roomRouteFixture) string { return f.opTok }, act: remove, status: 204},
		{name: "another member of the room", token: func(f *roomRouteFixture) string { return f.member2Tok }, act: remove, status: 403, code: "forbidden"},
		{name: "its author, as a moderator", token: func(f *roomRouteFixture) string { return f.carolTok }, act: remove, status: 403, code: "forbidden"},
		{name: "an operator who is not in the room", token: func(f *roomRouteFixture) string { return f.rootTok }, act: remove, status: 404, code: "channel_not_found"},
		{name: "a closed room's owner", token: func(f *roomRouteFixture) string { return f.memberTok }, act: remove, closed: true, status: 404, code: "channel_not_found"},
		{name: "its author edits it", token: func(f *roomRouteFixture) string { return f.carolTok }, act: edit, status: 200},
		{name: "the room's owner edits it", token: func(f *roomRouteFixture) string { return f.memberTok }, act: edit, status: 404, code: "message_not_found"},
		{name: "its author edits it in a closed room", token: func(f *roomRouteFixture) string { return f.carolTok }, act: edit, closed: true, status: 404, code: "channel_not_found"},
		{name: "its author deletes it", token: func(f *roomRouteFixture) string { return f.carolTok }, act: own, status: 204},
		{name: "the room's owner deletes it as theirs", token: func(f *roomRouteFixture) string { return f.memberTok }, act: own, status: 403, code: "forbidden"},
		{name: "its author deletes it in a closed room", token: func(f *roomRouteFixture) string { return f.carolTok }, act: own, closed: true, status: 404, code: "channel_not_found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomRouteFixture(t)
			// member-2 is a plain member of the room, though they manage its
			// lobby.
			room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.carol, f.op, f.member2)
			rec := f.do(t, http.MethodPost, "/v2/channels/den/messages", f.carolTok, `{"body":"before"}`)
			if rec.Code != http.StatusCreated {
				t.Fatalf("post = %d %s", rec.Code, rec.Body)
			}
			id := decodeBody[schema.PostMessageResponseV2](t, rec).Message.ID
			if tt.closed {
				if rec := f.do(t, http.MethodDelete, putRoomPath(room.ID), f.memberTok, ""); rec.Code != http.StatusNoContent {
					t.Fatalf("end = %d %s", rec.Code, rec.Body)
				}
			}
			base := fmt.Sprintf("/v2/channels/den/messages/%d", id)
			switch tt.act {
			case remove:
				rec = f.do(t, http.MethodDelete, base, tt.token(f), "")
			case edit:
				rec = f.do(t, http.MethodPut, base+"/body", tt.token(f), `{"body":"after"}`)
			case own:
				rec = f.do(t, http.MethodDelete, base+"/own", tt.token(f), "")
			}
			if rec.Code != tt.status {
				t.Fatalf("%s = %d %s, want %d", tt.act, rec.Code, rec.Body, tt.status)
			}
			if tt.code != "" {
				assertErrorBody(t, rec, tt.status, tt.code)
			}
			var changed bool
			if err := openTestDB(t, f.srv).QueryRow("SELECT body <> 'before' OR EXISTS (SELECT 1 FROM message_removals WHERE message_id = messages.id) FROM messages WHERE id = ?", id).Scan(&changed); err != nil {
				t.Fatal(err)
			}
			if changed != (tt.status/100 == 2) {
				t.Errorf("after %d, the message changed: %v", tt.status, changed)
			}
			assertErrorBody(t, f.do(t, http.MethodGet, base+"/revisions", f.opTok, ""), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
		})
	}
	t.Run("the room's owner in the lobby", func(t *testing.T) {
		f := newRoomRouteFixture(t)
		startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`)
		rec := f.do(t, http.MethodPost, "/v2/channels/town-square/messages", f.carolTok, `{"body":"hi"}`)
		id := decodeBody[schema.PostMessageResponseV2](t, rec).Message.ID
		assertErrorBody(t, f.do(t, http.MethodDelete, fmt.Sprintf("/v2/channels/town-square/messages/%d", id), f.memberTok, ""), http.StatusForbidden, "forbidden")
	})
}

// TestTemporaryRoomIsNoApprovalChannelOverREST: every way to name a room as
// the place approvals go, or to raise one there, is 409
// temporary_room_not_allowed.
func TestTemporaryRoomIsNoApprovalChannelOverREST(t *testing.T) {
	f := newRoomRouteFixture(t)
	// Invite-only, so that an agent can be added to it (issue #3235).
	room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den","access":"invite_only"}`, f.root)
	approval := string(mustJSONString(schema.CreateApprovalRequestV1{RequesterID: f.member.ID, ChannelID: room.ID, Title: "Ship it", Body: "now",
		Options: []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}}, Deadline: schema.NewTimestamp(time.Now().Add(time.Hour)), Quorum: 1}))
	for _, tt := range []struct{ name, method, path, token, body string }{
		{"link requests", "PUT", "/v1/join/settings", f.rootTok, fmt.Sprintf(`{"link_request_channel_id":%d}`, room.ID)},
		{"agent scope", "PUT", "/v1/agents/settings", f.rootTok, fmt.Sprintf(`{"scope_request_channel_id":%d}`, room.ID)},
		{"an AI administrator", "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.agent.ID), f.rootTok, fmt.Sprintf(
			`{"display_name":"a","tier":"A","capabilities":["admin.act","messages.read"],"channels":[{"channel_id":%d,"permissions":["read"]}],"permissions":["manage_members"],"admin":{"approval_channel_id":%d}}`, room.ID, room.ID)},
		{"an approval of the room's owner", "POST", "/v1/approvals", f.memberTok, approval},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertErrorBody(t, f.do(t, tt.method, tt.path, tt.token, tt.body), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
		})
	}
	t.Run("an agent's request_approval", func(t *testing.T) {
		ctx := context.Background()
		if _, err := f.srv.store.AddChannelMember(ctx, "system", room.ID, f.agent.ID, 0); err != nil {
			t.Fatal(err)
		}
		// No manifest names a room (issue #3235), so the grant is written while
		// the channel is an ordinary one.
		mark := func(temporary int) {
			if _, err := openTestDB(t, f.srv).Exec("UPDATE channels SET temporary = ? WHERE id = ?", temporary, room.ID); err != nil {
				t.Fatal(err)
			}
		}
		mark(0)
		setAgentManifest(t, f.srv, f.agent.ID, []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityApprovalsRequest}, room.ID)
		mark(1)
		out, err := mcpCallOutcome(f.srv, f.agTok, "request_approval", map[string]any{
			"channel_id": room.ID, "title": "t", "body": "b", "deadline": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"options": []map[string]any{{"id": "yes", "label": "Yes", "kind": "approve"}, {"id": "no", "label": "No", "kind": "reject"}},
		})
		if err != nil || !strings.Contains(fmt.Sprintf("%+v", out), schema.ErrorCodeTemporaryRoomNotAllowed) {
			t.Errorf("request_approval in a room = %+v, %v; want %s", out, err, schema.ErrorCodeTemporaryRoomNotAllowed)
		}
	})
	var n int
	if err := openTestDB(t, f.srv).QueryRow("SELECT COUNT(*) FROM approvals").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d approvals stored, %v", n, err)
	}
}

// TestStoredRoomIsNoApprovalChannel: the two settings that name an approval
// channel refuse a room, and a room that is in one all the same, written here
// straight to the database, raises nothing: 409, no approval, no request, no
// audit row of one and no notification. With the ordinary channel back in the
// setting the same request is raised, so the room was the reason.
func TestStoredRoomIsNoApprovalChannel(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermManageMembers)
	d.srv.makesRooms = true
	lobby, err := d.srv.store.CreateChannel(ctx, "lounge")
	if err != nil {
		t.Fatal(err)
	}
	openForRooms(t, d.authFixture, lobby)
	no := false
	if _, err := d.srv.store.PutChannelMember(ctx, "system", lobby.ID, d.alice.ID, 0, &no); err != nil {
		t.Fatal(err)
	}
	room := startRoom(t, d.authFixture, d.aliceTok, "lounge", `{}`, d.root)

	// A member without a link right, and an operator who sponsors an agent.
	dan, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "dan")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.store.SetMayInvite(ctx, principalActorOf(d.root.ID), dan.ID, false); err != nil {
		t.Fatal(err)
	}
	_, danTok := mustCredential(t, d.authFixture, dan.ID, nil)
	ola, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "ola")
	if err != nil {
		t.Fatal(err)
	}
	promote(t, d.authFixture, ola)
	_, olaTok := mustCredential(t, d.authFixture, ola.ID, nil)
	bot, err := d.srv.store.CreateAgentSponsoredAs(ctx, "system", "ola-bot", ola.ID)
	if err != nil {
		t.Fatal(err)
	}

	notified := func() int {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.notified)
	}
	setTo := func(key string, id int64) {
		t.Helper()
		if _, err := d.db.Exec(`INSERT INTO server_settings (key, value, updated_at) VALUES (?, ?, 0)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, fmt.Sprint(id)); err != nil {
			t.Fatal(err)
		}
	}
	for i, tt := range []struct {
		name, setting, method, path, token, body string
		status                                   int // once the channel is an ordinary one
	}{
		{"a link request", "link_request_channel_id", "POST", "/v2/invites/requests", danTok, `{"note":"for a friend"}`, http.StatusCreated},
		{"a scope request", "agent_scope_request_channel_id", "PUT", fmt.Sprintf("/v1/principals/%d/manifest", bot.ID), olaTok,
			`{"display_name":"bot","tier":"A","capabilities":["messages.read"]}`, http.StatusAccepted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			count := func() (out [4]int) {
				t.Helper()
				if err := d.db.QueryRow(`SELECT (SELECT COUNT(*) FROM approvals), (SELECT COUNT(*) FROM member_link_requests),
					(SELECT COUNT(*) FROM agent_scope_requests), (SELECT COUNT(*) FROM audit_events WHERE action = ?)`, store.AuditApprovalCreated).
					Scan(&out[0], &out[1], &out[2], &out[3]); err != nil {
					t.Fatal(err)
				}
				return out
			}
			before := count()
			setTo(tt.setting, room.ID)
			assertErrorBody(t, d.do(t, tt.method, tt.path, tt.token, tt.body), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
			if after := count(); after != before {
				t.Errorf("the refusal wrote approvals, requests or audit rows: %v -> %v", before, after)
			}
			setTo(tt.setting, d.approvalCh.ID)
			if rec := d.do(t, tt.method, tt.path, tt.token, tt.body); rec.Code != tt.status {
				t.Fatalf("in an ordinary channel = %d %s, want %d", rec.Code, rec.Body, tt.status)
			}
			// The notification of the raised request arrives, and is the only
			// one: the refused request sent none before it.
			d.waitNtfy(t, i+1, tt.name)
			if n := notified(); n != i+1 {
				t.Errorf("%d notifications, want %d", n, i+1)
			}
		})
	}
}

// TestTemporaryRoomOwnerCannotDecideFullChain is the approval-path chain of
// issue #3234 (CLAUDE.md rule 3), over REST and against a real ntfy endpoint:
//
//	request -> notify -> refuse the room's owner -> resolve -> audit
//
// alice makes a room and so owns and manages it. bea raises an ordinary
// approval in a channel where alice is a plain member: alice is refused, since
// a room's manager grant is no right to decide elsewhere, and the owner, who
// holds can_decide there, resolves it. Then the gated arm: a link request in
// the approval channel, where alice does hold can_decide but, owning a room,
// still holds no manage_members: ErrDecisionNeedsPermission, and the owner
// resolves that one too. No decision of alice's is in the trail.
func TestTemporaryRoomOwnerCannotDecideFullChain(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermManageMembers)
	d.srv.makesRooms = true
	lobby, err := d.srv.store.CreateChannel(ctx, "lounge")
	if err != nil {
		t.Fatal(err)
	}
	openForRooms(t, d.authFixture, lobby)
	ops, err := d.srv.store.CreateChannel(ctx, "ops")
	if err != nil {
		t.Fatal(err)
	}
	bea, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "bea")
	if err != nil {
		t.Fatal(err)
	}
	_, beaTok := mustCredential(t, d.authFixture, bea.ID, nil)
	yes, no := true, false
	for _, m := range []struct {
		ch     int64
		who    int64
		decide *bool
	}{{lobby.ID, d.alice.ID, &no}, {ops.ID, d.alice.ID, &no}, {ops.ID, bea.ID, &no}, {ops.ID, d.root.ID, &yes}} {
		if _, err := d.srv.store.PutChannelMember(ctx, "system", m.ch, m.who, 0, m.decide); err != nil {
			t.Fatal(err)
		}
	}
	room := startRoom(t, d.authFixture, d.aliceTok, "lounge", `{}`, bea)
	if manages, err := d.srv.store.ManagesChannel(ctx, room.ID, d.alice.ID); err != nil || !manages {
		t.Fatalf("alice manages her room = %v, %v", manages, err)
	}

	// Request and notify.
	rec := d.do(t, "POST", "/v1/approvals", beaTok, string(mustJSONString(schema.CreateApprovalRequestV1{RequesterID: bea.ID, ChannelID: ops.ID, Title: "Ship it", Body: "now",
		Options: []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}}, Deadline: schema.NewTimestamp(time.Now().Add(time.Hour)), Quorum: 1})))
	if rec.Code != http.StatusCreated {
		t.Fatalf("raise = %d %s", rec.Code, rec.Body)
	}
	plain := decodeBody[schema.CreateApprovalResponseV1](t, rec).Approval.ID
	d.waitNtfy(t, 1, "the approval request")

	// The room's owner is a plain member there.
	decide := func(id int64, option string) *httptest.ResponseRecorder {
		return d.do(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", id), d.aliceTok, fmt.Sprintf(`{"option_id":%q,"reason":"mine"}`, option))
	}
	assertErrorBody(t, decide(plain, "yes"), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	d.stillPending(t, plain)
	d.decide(t, plain, "yes")
	d.waitNtfy(t, 2, "the resolution")

	// The gated arm.
	gated := raiseLinkRequest(t, d.authFixture, d.approvalCh.ID, "cam")
	d.waitNtfy(t, 3, "the link request")
	if _, err := d.srv.store.PutChannelMember(ctx, "system", d.approvalCh.ID, d.alice.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	rec = decide(gated, store.MemberLinkRequestApproveOption)
	assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if !strings.Contains(rec.Body.String(), "holds its permission") {
		t.Errorf("alice's refusal = %s; want the missing-permission refusal", rec.Body)
	}
	if _, _, err := d.srv.store.CastMemberDecision(ownDecidingCredential(t, d, d.alice.ID), gated, d.alice.ID, store.MemberLinkRequestApproveOption, "mine"); !errors.Is(err, store.ErrDecisionNeedsPermission) {
		t.Errorf("alice at the store = %v, want ErrDecisionNeedsPermission", err)
	}
	d.stillPending(t, gated)
	d.decide(t, gated, store.MemberLinkRequestApproveOption)
	d.waitNtfy(t, 4, "the second resolution")

	// Audit, in order.
	watched := map[string]bool{schema.AuditActionTemporaryRoomCreated: true, store.AuditApprovalCreated: true, store.AuditDecisionCast: true, store.AuditApprovalResolved: true}
	var chain []string
	for _, e := range d.audit(t) {
		if watched[e.Action] {
			chain = append(chain, e.Action+" "+e.Subject+" "+e.Actor)
		}
	}
	alice, root := principalActorOf(d.alice.ID), principalActorOf(d.root.ID)
	link, err := d.srv.store.ApprovalByID(ctx, gated)
	if err != nil {
		t.Fatal(err)
	}
	a, g := fmt.Sprintf("approval:%d", plain), fmt.Sprintf("approval:%d", gated)
	want := []string{
		schema.AuditActionTemporaryRoomCreated + fmt.Sprintf(" channel:%d ", room.ID) + alice,
		store.AuditApprovalCreated + " " + a + " " + principalActorOf(bea.ID),
		store.AuditDecisionCast + " " + a + " " + root,
		store.AuditApprovalResolved + " " + a + " system",
		store.AuditApprovalCreated + " " + g + " " + principalActorOf(link.RequesterID),
		store.AuditDecisionCast + " " + g + " " + root,
		store.AuditApprovalResolved + " " + g + " system",
	}
	if !slices.Equal(chain, want) {
		t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
	}
}

func (d *doorFixture) stillPending(t *testing.T, id int64) {
	t.Helper()
	if a, err := d.srv.store.ApprovalByID(context.Background(), id); err != nil || a.State != schema.ApprovalStatePending {
		t.Fatalf("after the refusal, approval = %+v, %v; want pending", a, err)
	}
}

// TestTemporaryRoomOwnerStopsAShare: the room's owner stops a plain member's
// screen share, and not that of a member who holds manage_channels.
func TestTemporaryRoomOwnerStopsAShare(t *testing.T) {
	for _, tt := range []struct {
		name     string
		operator bool // ann, who shares, is an operator
		status   int
	}{
		{"a member's", false, http.StatusNoContent},
		{"an operator's", true, http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newShareFixture(t)
			ctx := context.Background()
			if tt.operator {
				// Written as is: a promotion would end ann's session.
				if _, err := openTestDB(t, f.srv).Exec("UPDATE principals SET role = 'operator' WHERE id = ?", f.ids["ann"]); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.srv.store.SetChannelMemberManages(ctx, "system", f.ops.ID, f.ids["ann2"], true); err != nil {
				t.Fatal(err)
			}
			if _, err := openTestDB(t, f.srv).Exec("UPDATE channels SET temporary = 1, lobby_id = ?, room_owner_id = ? WHERE id = ?", f.ops2.ID, f.ids["ann2"], f.ops.ID); err != nil {
				t.Fatal(err)
			}
			f.mustClaim(t, "ann")
			res := f.callREST(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops/voice/share?principal=%d", f.ids["ann"]), f.tokens["ann2"], "")
			if res.status != tt.status {
				t.Fatalf("stop = %d %s, want %d", res.status, res.body, tt.status)
			}
			if still := f.granted(t, room, "ann"); still != (tt.status == http.StatusForbidden) {
				t.Errorf("after %d the share is granted: %v", res.status, still)
			}
		})
	}
}
