package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3235 (Permissions V2 B3f): joining a temporary room, being added to
// it, switching its access, its bans, and what each refusal says, over REST.

func joinRoomPath(id int64) string { return fmt.Sprintf("/v1/temporary-rooms/%d/join", id) }

// sameAsNone fails unless a request on the room is answered exactly as the
// same request on no channel at all, with 404 channel_not_found.
func (f *roomRouteFixture) sameAsNone(t *testing.T, who, tok, method string, path func(name string, id int64) string, room schema.ChannelV0, body string) {
	t.Helper()
	got := f.do(t, method, path(room.Name, room.ID), tok, body)
	none := f.do(t, method, path("never-made", 987654), tok, body)
	if got.Code != http.StatusNotFound || !strings.Contains(got.Body.String(), "channel_not_found") || none.Code != got.Code || none.Body.String() != got.Body.String() {
		t.Errorf("%s: %s %s = %d %s, and for no channel %d %s; want the same 404", who, method, path(room.Name, room.ID), got.Code, got.Body, none.Code, none.Body)
	}
}

func (f *roomRouteFixture) inRoom(t *testing.T, channelID, principalID int64) bool {
	t.Helper()
	in, err := f.srv.store.IsChannelMember(context.Background(), channelID, principalID)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// TestJoinTemporaryRoomRoute: every answer of the join route, and that a
// refused join leaves the caller outside.
func TestJoinTemporaryRoomRoute(t *testing.T) {
	carol := func(f *roomRouteFixture) string { return f.carolTok }
	root := func(t *testing.T, f *roomRouteFixture, method, path, body string) {
		t.Helper()
		if rec := f.do(t, method, path, f.rootTok, body); rec.Code/100 != 2 {
			t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
		}
	}
	for _, tt := range []struct {
		name   string
		setup  func(t *testing.T, f *roomRouteFixture, room schema.ChannelV0)
		token  func(f *roomRouteFixture) string
		id     func(f *roomRouteFixture, room int64) int64
		body   string
		status int
		code   string
	}{
		{name: "a member", token: carol, status: 201},
		{name: "a member already in it", token: func(f *roomRouteFixture) string { return f.memberTok }, status: 200},
		{name: "an operator", token: func(f *roomRouteFixture) string { return f.opTok }, body: `{"confirm_operator_standing":true}`, status: 201},
		{name: "banned from the lobby", token: carol, setup: func(t *testing.T, f *roomRouteFixture, _ schema.ChannelV0) {
			root(t, f, "PUT", fmt.Sprintf("/v1/channels/town-square/bans/%d", f.carol.ID), "")
		}, status: 403, code: schema.ErrorCodeChannelNotJoinable},
		{name: "banned from the room", token: carol, setup: func(t *testing.T, f *roomRouteFixture, _ schema.ChannelV0) {
			root(t, f, "PUT", fmt.Sprintf("/v1/channels/den/bans/%d", f.carol.ID), "")
		}, status: 403, code: schema.ErrorCodeChannelNotJoinable},
		{name: "stopped from using voice", token: carol, setup: func(t *testing.T, f *roomRouteFixture, _ schema.ChannelV0) {
			if _, err := f.srv.store.SetVoiceAllowed(context.Background(), "system", 0, f.carol.ID, false); err != nil {
				t.Fatal(err)
			}
		}, status: 403, code: schema.ErrorCodePermissionDenied},
		{name: "a full room", token: carol, setup: func(t *testing.T, f *roomRouteFixture, room schema.ChannelV0) {
			root(t, f, "PUT", putRoomPath(room.ID), `{"capacity":1}`)
		}, status: 409, code: schema.ErrorCodeRoomFull},
		{name: "a guest", token: func(f *roomRouteFixture) string { return f.guestTok }, status: 403, code: "guest_not_allowed"},
		{name: "an agent", token: func(f *roomRouteFixture) string { return f.agTok }, status: 403, code: "forbidden"},
		{name: "no credential", token: func(*roomRouteFixture) string { return "" }, status: 401, code: "unauthenticated"},
		{name: "a body with something else in it", token: carol, body: `{"can_decide":true}`, status: 400, code: "invalid_request"},
		{name: "an id that is no number", token: carol, id: func(*roomRouteFixture, int64) int64 { return -1 }, status: 400, code: "invalid_request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomRouteFixture(t)
			room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`)
			if tt.setup != nil {
				tt.setup(t, f, room)
			}
			id := room.ID
			if tt.id != nil {
				id = tt.id(f, id)
			}
			rec := f.do(t, http.MethodPost, joinRoomPath(id), tt.token(f), tt.body)
			if tt.code != "" {
				assertErrorBody(t, rec, tt.status, tt.code)
				if f.inRoom(t, room.ID, f.carol.ID) {
					t.Error("a refused join let carol in")
				}
				return
			}
			if rec.Code != tt.status {
				t.Fatalf("join = %d %s, want %d", rec.Code, rec.Body, tt.status)
			}
			got := decodeBody[schema.JoinChannelResponseV1](t, rec)
			if got.Channel.ID != room.ID || !got.Channel.Temporary || !f.inRoom(t, room.ID, got.Member.PrincipalID) {
				t.Errorf("answer = %+v", got)
			}
		})
	}
}

// TestRoomIsNothingToOutsiders: to someone who is not in it, an invite-only
// room, a closed room, an ordinary channel's id and an id nobody uses are one
// answer on the join route; and once a room is switched to invite-only, every
// route that names it answers as if it were not there. The manager of its
// lobby is such an outsider (ADR-014 A3).
func TestRoomIsNothingToOutsiders(t *testing.T) {
	f := newRoomRouteFixture(t)
	den := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`)
	// While anyone may join it, an outsider sees it listed.
	if rec := f.do(t, "GET", "/v1/directory/channels", f.carolTok, ""); !strings.Contains(rec.Body.String(), `"den"`) {
		t.Errorf("the directory does not list a member-visible room: %s", rec.Body)
	}
	if rec := f.do(t, "PUT", putRoomPath(den.ID), f.memberTok, `{"access":"invite_only"}`); rec.Code != http.StatusOK {
		t.Fatalf("switch = %d %s", rec.Code, rec.Body)
	}
	carol := itoa(f.carol.ID)
	for _, who := range []struct{ name, tok string }{{"carol", f.carolTok}, {"the lobby's manager", f.member2Tok}} {
		if rec := f.do(t, "GET", "/v1/directory/channels", who.tok, ""); strings.Contains(rec.Body.String(), `"den"`) {
			t.Errorf("%s still sees the room listed: %s", who.name, rec.Body)
		}
		for _, rq := range []struct {
			method, body string
			path         func(name string, id int64) string
		}{
			{"POST", "", func(_ string, id int64) string { return joinRoomPath(id) }},
			{"PUT", `{"access":"member_visible"}`, func(_ string, id int64) string { return putRoomPath(id) }},
			{"POST", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/join" }},
			{"POST", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/leave" }},
			{"GET", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/members" }},
			{"POST", `{"id":` + carol + `}`, func(name string, _ int64) string { return "/v1/channels/" + name + "/members" }},
			{"PUT", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/members/" + carol }},
			{"GET", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/bans" }},
			{"DELETE", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/bans/" + carol }},
			{"GET", "", func(name string, _ int64) string { return "/v2/channels/" + name + "/messages" }},
			{"GET", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/voice" }},
		} {
			f.sameAsNone(t, who.name, who.tok, rq.method, rq.path, den, rq.body)
		}
	}
	// A closed room and an ordinary channel, by id.
	loft := startRoom(t, f.authFixture, f.carolTok, f.pubJoined.Name, `{"name":"loft"}`)
	if _, err := openTestDB(t, f.srv).Exec("UPDATE channels SET archived_at = 5 WHERE id = ?", loft.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{loft.ID, f.pubOther.ID} {
		f.sameAsNone(t, "member2", f.member2Tok, "POST", func(_ string, id int64) string { return joinRoomPath(id) }, schema.ChannelV0{ID: id}, "")
	}
	if n := len(f.auditOf(t, store.AuditMemberAdded)); f.inRoom(t, den.ID, f.member2.ID) || f.inRoom(t, den.ID, f.carol.ID) || n == 0 {
		t.Error("an outsider got in")
	}
}

// TestLobbyManagerNeitherSwitchesNorAdds is ADR-014 A3 over REST: while a room
// has an owner, the manager of its lobby changes neither who may come in nor
// who is in, in a member-visible room and an invite-only one, whether they are
// in the room (403) or not (the 404 of no channel). The room's owner and a
// holder of manage_channels do both.
func TestLobbyManagerNeitherSwitchesNorAdds(t *testing.T) {
	for _, access := range []schema.TemporaryRoomAccess{schema.TemporaryRoomMemberVisible, schema.TemporaryRoomInviteOnly} {
		other := schema.TemporaryRoomInviteOnly
		if access == other {
			other = schema.TemporaryRoomMemberVisible
		}
		type request struct {
			what, method, body string
			path               func(name string, id int64) string
		}
		requests := func(f *roomRouteFixture) []request {
			return []request{
				{"switches it", "PUT", fmt.Sprintf(`{"access":%q}`, other), func(_ string, id int64) string { return putRoomPath(id) }},
				{"adds carol", "POST", fmt.Sprintf(`{"id":%d}`, f.carol.ID), func(name string, _ int64) string { return "/v1/channels/" + name + "/members" }},
				{"puts carol in", "PUT", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/members/" + itoa(f.carol.ID) }},
				{"puts themselves in", "PUT", "", func(name string, _ int64) string { return "/v1/channels/" + name + "/members/" + itoa(f.member2.ID) }},
			}
		}
		unchanged := func(t *testing.T, f *roomRouteFixture, room schema.ChannelV0, self bool) {
			t.Helper()
			ch, err := f.srv.store.ChannelByID(context.Background(), room.ID)
			if err != nil || ch.Visibility != room.Visibility || f.inRoom(t, room.ID, f.carol.ID) || f.inRoom(t, room.ID, f.member2.ID) != self {
				t.Errorf("the room changed: %+v, %v", ch, err)
			}
		}
		start := func(t *testing.T, others ...store.Principal) (*roomRouteFixture, schema.ChannelV0) {
			f := newRoomRouteFixture(t)
			return f, startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, fmt.Sprintf(`{"name":"den","access":%q}`, access), others...)
		}
		t.Run(string(access)+"/not in the room", func(t *testing.T) {
			f, room := start(t)
			for _, rq := range requests(f) {
				f.sameAsNone(t, "the lobby's manager "+rq.what, f.member2Tok, rq.method, rq.path, room, rq.body)
			}
			unchanged(t, f, room, false)
		})
		t.Run(string(access)+"/in the room", func(t *testing.T) {
			f := newRoomRouteFixture(t)
			room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, fmt.Sprintf(`{"name":"den","access":%q}`, access), f.member2)
			for _, rq := range requests(f) {
				rec := f.do(t, rq.method, rq.path(room.Name, room.ID), f.member2Tok, rq.body)
				if rec.Code != http.StatusForbidden {
					t.Errorf("the lobby's manager %s = %d %s, want 403", rq.what, rec.Code, rec.Body)
				}
			}
			unchanged(t, f, room, true)
		})
		for _, by := range []struct {
			name string
			tok  func(f *roomRouteFixture) string
		}{{"its owner", func(f *roomRouteFixture) string { return f.memberTok }}, {"an operator", func(f *roomRouteFixture) string { return f.opTok }}} {
			t.Run(string(access)+"/"+by.name, func(t *testing.T) {
				f, room := start(t)
				if _, err := f.srv.store.AddChannelMember(context.Background(), "system", room.ID, f.op.ID, 0); err != nil {
					t.Fatal(err)
				}
				for _, rq := range requests(f)[:3] {
					if rec := f.do(t, rq.method, rq.path(room.Name, room.ID), by.tok(f), rq.body); rec.Code/100 != 2 {
						t.Errorf("%s %s = %d %s", by.name, rq.what, rec.Code, rec.Body)
					}
				}
				if !f.inRoom(t, room.ID, f.carol.ID) {
					t.Error("carol was not added")
				}
			})
		}
	}
}

// TestTemporaryRoomBansAndLeavingOverREST: the room's owner bans, lists and
// lifts; a plain member leaves, and so does the last one.
func TestTemporaryRoomBansAndLeavingOverREST(t *testing.T) {
	f := newRoomRouteFixture(t)
	room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den","access":"invite_only"}`, f.carol, f.member2)
	ban := fmt.Sprintf("/v1/channels/den/bans/%d", f.carol.ID)
	steps := []struct {
		what, method, path, tok, body string
		status                        int
	}{
		{"the owner bans carol", "PUT", ban, f.memberTok, "", 204},
		{"a member of the room reads the bans", "GET", "/v1/channels/den/bans", f.member2Tok, "", 403},
		{"the owner reads them", "GET", "/v1/channels/den/bans", f.memberTok, "", 200},
		{"the owner adds carol, who is banned", "POST", "/v1/channels/den/members", f.memberTok, fmt.Sprintf(`{"id":%d}`, f.carol.ID), 404},
		{"the owner lifts it", "DELETE", ban, f.memberTok, "", 204},
		{"the owner adds carol again", "POST", "/v1/channels/den/members", f.memberTok, fmt.Sprintf(`{"id":%d}`, f.carol.ID), 201},
		{"carol leaves", "POST", "/v1/channels/den/leave", f.carolTok, "", 204},
		{"the owner removes member-2", "DELETE", fmt.Sprintf("/v1/channels/den/members/%d", f.member2.ID), f.memberTok, "", 204},
		{"the owner leaves an empty room", "POST", "/v1/channels/den/leave", f.memberTok, "", 204},
	}
	for _, s := range steps {
		rec := f.do(t, s.method, s.path, s.tok, s.body)
		if rec.Code != s.status {
			t.Fatalf("%s = %d %s, want %d", s.what, rec.Code, rec.Body, s.status)
		}
		if s.method == "GET" && s.status == 200 && !strings.Contains(rec.Body.String(), fmt.Sprintf(`"principal_id":%d`, f.carol.ID)) {
			t.Errorf("the bans = %s, want carol's", rec.Body)
		}
	}
	for _, p := range []store.Principal{f.member, f.carol, f.member2} {
		if f.inRoom(t, room.ID, p.ID) || !f.inRoom(t, f.pubJoined.ID, p.ID) {
			t.Errorf("%s should be out of the room and in the lobby", p.Name)
		}
	}
}

// TestRoomRefusalsOverREST is 03 §6.9's explicit refusals where the room is
// named in a body or by a stored link: 409 temporary_room_not_allowed, with one
// access_denied row naming the room, whoever is refused.
func TestRoomRefusalsOverREST(t *testing.T) {
	f := newRoomRouteFixture(t)
	room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.root, f.op)
	settings := fmt.Sprintf("/v1/channels/%d/settings", room.ID)
	link := decodeBody[schema.CreateInviteResponseV2](t, f.do(t, "POST", "/v2/invites", f.rootTok, `{"kind":"member","landing_channels":["back-porch"]}`))
	if _, err := openTestDB(t, f.srv).Exec("UPDATE invite_channels SET channel_id = ? WHERE invite_id = ?", room.ID, link.Invite.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.AddChannelMember(context.Background(), "system", f.pubJoined.ID, f.agent.ID, 0); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, method, path, tok, body string }{
		{"a landing channel", "POST", "/v2/invites", f.rootTok, `{"kind":"member","landing_channels":["den"]}`},
		{"previewing a link that names it", "POST", "/v2/invites/preview", "", fmt.Sprintf(`{"code":%q}`, link.Code)},
		{"redeeming a link that names it", "POST", "https://example.com/v2/invites/redeem", "", fmt.Sprintf(`{"code":%q,"name":"newcomer","password":%q}`, link.Code, testJoinPassword)},
		{"the owner of the room adds an agent", "PUT", fmt.Sprintf("/v1/channels/den/members/%d", f.agent.ID), f.memberTok, ""},
		{"a manifest's grant", "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.agent.ID), f.rootTok, fmt.Sprintf(`{"display_name":"a","tier":"A","capabilities":["messages.read"],"channels":[{"channel_id":%d,"permissions":["read"]}]}`, room.ID)},
		{"a hook", "POST", "/v1/hooks", f.rootTok, fmt.Sprintf(`{"channel":"den","principal":%d}`, f.root.ID)},
		{"a default channel, by its settings", "PUT", settings, f.rootTok, `{"default":true}`},
		{"a default channel, by open_channels", "PUT", "/v1/join/settings", f.rootTok, `{"open_channels":["den"]}`},
		{"its visibility, by its settings", "PUT", settings, f.rootTok, `{"visibility":"private"}`},
		{"an ordinary join", "POST", "/v1/channels/den/join", f.carolTok, ""},
		{"a net", "POST", "/v1/channels/den/nets", f.rootTok, `{"name":"alpha"}`},
		{"a bot policy", "PUT", "/v1/channels/den/bot-policy", f.rootTok, `{"bots":"any"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			denied := func() (n int) {
				for _, e := range f.auditOf(t, "access_denied") {
					if strings.Contains(e.Detail, fmt.Sprintf("target=channel:%d reason=%s", room.ID, schema.ErrorCodeTemporaryRoomNotAllowed)) {
						n++
					}
				}
				return n
			}
			before := denied()
			rec := f.do(t, tt.method, tt.path, tt.tok, tt.body)
			assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
			if strings.Contains(rec.Body.String(), link.Code) {
				t.Error("the answer repeats the link's code")
			}
			if n := denied() - before; n != 1 {
				t.Errorf("%d access_denied rows of the room, want 1", n)
			}
		})
	}
	for _, e := range f.audit(t) {
		if strings.Contains(e.Detail+e.Subject, link.Code) {
			t.Errorf("audit row %d holds the link's code", e.ID)
		}
	}
	ch, err := f.srv.store.ChannelByID(context.Background(), room.ID)
	if err != nil || ch.IsDefault || ch.Visibility != schema.ChannelPublic {
		t.Errorf("the room = %+v, %v", ch, err)
	}
}

// TestDoorAddsNobodyToARoom: the AI-admin door's add_channel_member is refused
// a temporary room by the route it dispatches to, and works on an ordinary
// channel.
func TestDoorAddsNobodyToARoom(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermManageChannels)
	d.srv.makesRooms = true
	lobby, err := d.srv.store.CreateChannel(ctx, "lounge")
	if err != nil {
		t.Fatal(err)
	}
	openForRooms(t, d.authFixture, lobby)
	for _, id := range []int64{d.alice.ID, d.agent.ID} {
		if _, err := d.srv.store.AddChannelMember(ctx, "system", lobby.ID, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	bea, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "bea")
	if err != nil {
		t.Fatal(err)
	}
	for _, access := range []schema.TemporaryRoomAccess{schema.TemporaryRoomMemberVisible, schema.TemporaryRoomInviteOnly} {
		room := startRoom(t, d.authFixture, d.aliceTok, "lounge", fmt.Sprintf(`{"name":"den %s","access":%q}`, access, access))
		add := func(channelID int64) schema.AdminActionResultV1 {
			t.Helper()
			rec := d.do(t, "POST", "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionAddChannelMember, &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: channelID}, fmt.Sprintf(`{"principal_id":%d}`, bea.ID), ""))
			return decodeBody[schema.AdminActionResultV1](t, rec)
		}
		if res := add(room.ID); res.HTTPStatus != http.StatusConflict || !strings.Contains(string(res.Result), schema.ErrorCodeTemporaryRoomNotAllowed) || d.isMember(t, room.ID, bea.ID) {
			t.Errorf("%s: the door's add = %+v, bea in the room %v", access, res, d.isMember(t, room.ID, bea.ID))
		}
		if _, err := openTestDB(t, d.srv).Exec("UPDATE channels SET archived_at = 5 WHERE id = ?", room.ID); err != nil {
			t.Fatal(err)
		}
	}
	rec := d.do(t, "POST", "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionAddChannelMember, &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: lobby.ID}, fmt.Sprintf(`{"principal_id":%d}`, bea.ID), ""))
	if res := decodeBody[schema.AdminActionResultV1](t, rec); res.HTTPStatus/100 != 2 || !d.isMember(t, lobby.ID, bea.ID) {
		t.Errorf("the door's add to an ordinary channel = %+v", res)
	}
}

// newDoorRoomFixture is a door fixture whose agent holds manage_channels, with
// lobby "lounge", which alice, bea and the agent are in, and alice's
// invite-only room "den", which bea is in and cleo is banned from.
func newDoorRoomFixture(t *testing.T) (d *doorFixture, lobby store.Channel, room schema.ChannelV0, bea, cleo store.Principal) {
	t.Helper()
	ctx := context.Background()
	d = newDoorFixture(t, schema.PermManageChannels)
	d.srv.makesRooms = true
	var err error
	if lobby, err = d.srv.store.CreateChannel(ctx, "lounge"); err != nil {
		t.Fatal(err)
	}
	openForRooms(t, d.authFixture, lobby)
	for name, p := range map[string]*store.Principal{"bea": &bea, "cleo": &cleo} {
		if *p, err = d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int64{d.alice.ID, bea.ID, d.agent.ID} {
		if _, err := d.srv.store.AddChannelMember(ctx, "system", lobby.ID, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	room = startRoom(t, d.authFixture, d.aliceTok, "lounge", `{"name":"den","access":"invite_only"}`, bea)
	if rec := d.do(t, "PUT", fmt.Sprintf("/v1/channels/den/bans/%d", cleo.ID), d.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("ban cleo = %d %s", rec.Code, rec.Body)
	}
	return d, lobby, room, bea, cleo
}

// TestDoorAndARoomsBans: the admin door neither lists a room's bans nor lifts
// one, whoever is at the door: 409 temporary_room_not_allowed with one
// access_denied row. A request that would need an approval is refused when it
// is made, so nobody is asked; one approved while the channel was no room is
// refused when it runs. Over REST the room's owner and the community's owner
// still do both, and the door still bans from a room and removes from one, by
// approval.
func TestDoorAndARoomsBans(t *testing.T) {
	ctx := context.Background()
	d, _, room, bea, cleo := newDoorRoomFixture(t)
	target := func(id int64) *schema.AdminTargetV1 {
		return &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: id}
	}
	member := func(p store.Principal) string { return fmt.Sprintf(`{"principal_id":%d}`, p.ID) }
	count := func(query string, args ...any) (n int) {
		t.Helper()
		if err := d.db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	raised := func() int { return count("SELECT COUNT(*) FROM approvals") }
	denied := func(roomID int64) int {
		return count("SELECT COUNT(*) FROM audit_events WHERE action = 'access_denied' AND detail LIKE ?",
			fmt.Sprintf("%%target=channel:%d reason=%s%%", roomID, schema.ErrorCodeTemporaryRoomNotAllowed))
	}
	banned := func(channelID int64, p store.Principal) bool {
		t.Helper()
		is, err := d.srv.store.IsChannelBanned(ctx, channelID, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	// ran wants an answer of the dispatched route: 409, saying nothing else.
	ran := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("answer = %d %s", rec.Code, rec.Body)
		}
		res := decodeBody[schema.AdminActionResultV1](t, rec)
		if res.HTTPStatus != http.StatusConflict || !strings.Contains(string(res.Result), `"`+schema.ErrorCodeTemporaryRoomNotAllowed+`"`) || strings.Contains(string(res.Result), "cleo") {
			t.Errorf("answer = %+v %s, want 409 %s", res, res.Result, schema.ErrorCodeTemporaryRoomNotAllowed)
		}
	}
	refused := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
	}
	list, unban := submitBody(schema.AdminActionListChannelBans, target(room.ID), "", ""), submitBody(schema.AdminActionUnbanChannelMember, target(room.ID), member(cleo), "")
	needApproval := func(t *testing.T) {
		if _, err := d.db.Exec(`UPDATE agent_manifests SET admin = json_set(admin, '$.require_approval', json('["list_channel_bans"]')) WHERE principal_id = ?`, d.agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, tok, body string
		setup           func(t *testing.T)
		want            func(*testing.T, *httptest.ResponseRecorder)
	}{
		{"an agent lists them", d.agentTok, list, nil, ran},
		{"an agent lifts one", d.agentTok, unban, nil, refused},
		{"an owner at the door lists them", d.rootTok, list, nil, ran},
		{"an owner at the door lifts one", d.rootTok, unban, nil, ran},
		{"an agent whose manifest gates the list", d.agentTok, list, needApproval, refused},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setup != nil {
				tt.setup(t)
			}
			approvals, rows := raised(), denied(room.ID)
			tt.want(t, d.do(t, "POST", "/v1/admin/actions", tt.tok, tt.body))
			if n := raised() - approvals; n != 0 {
				t.Errorf("%d approvals raised, want none", n)
			}
			if n := denied(room.ID) - rows; n != 1 {
				t.Errorf("%d access_denied rows of the room, want 1", n)
			}
			if !banned(room.ID, cleo) {
				t.Error("cleo's ban is gone")
			}
		})
	}

	t.Run("a lift approved for a channel that is a room when it runs", func(t *testing.T) {
		ops, err := d.srv.store.CreateChannel(ctx, "ops")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.srv.store.BanChannelMember(ctx, "system", ops.ID, cleo.ID, 0); err != nil {
			t.Fatal(err)
		}
		id := d.submitGated(t, submitBody(schema.AdminActionUnbanChannelMember, target(ops.ID), member(cleo), ""))
		d.decide(t, id, "run")
		if _, err := d.db.Exec("UPDATE channels SET temporary = 1 WHERE id = ?", ops.ID); err != nil {
			t.Fatal(err)
		}
		ran(t, d.run(t, id, d.agentTok))
		if !banned(ops.ID, cleo) || denied(ops.ID) != 1 {
			t.Errorf("cleo banned %v, access_denied rows %d; want true and 1", banned(ops.ID, cleo), denied(ops.ID))
		}
	})

	t.Run("over REST", func(t *testing.T) {
		path := fmt.Sprintf("/v1/channels/den/bans/%d", cleo.ID)
		for _, who := range []struct{ name, tok string }{{"the room's owner", d.aliceTok}, {"the community's owner", d.rootTok}} {
			if rec := d.do(t, "GET", "/v1/channels/den/bans", who.tok, ""); rec.Code != http.StatusOK || len(decodeBody[schema.ListChannelBansResponseV1](t, rec).Bans) != 1 {
				t.Errorf("%s lists the bans = %d %s", who.name, rec.Code, rec.Body)
			}
		}
		if rec := d.do(t, "DELETE", path, d.rootTok, ""); rec.Code != http.StatusNoContent || banned(room.ID, cleo) {
			t.Errorf("the community's owner lifts it = %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("the door's ban and removal", func(t *testing.T) {
		for _, tt := range []struct {
			action schema.AdminAction
			who    store.Principal
		}{{schema.AdminActionRemoveChannelMember, bea}, {schema.AdminActionBanChannelMember, d.alice}} {
			id := d.submitGated(t, submitBody(tt.action, target(room.ID), member(tt.who), ""))
			d.decide(t, id, "run")
			if res := decodeBody[schema.AdminActionResultV1](t, d.run(t, id, d.agentTok)); res.HTTPStatus != http.StatusNoContent || d.isMember(t, room.ID, tt.who.ID) {
				t.Errorf("%s = %+v %s", tt.action, res, res.Result)
			}
		}
	})
}

// TestLobbyBanApprovalText is what the decider of the door's ban reads. For an
// ordinary channel it is word for word what it always was. For a lobby one line
// more says that the ban reaches its rooms, the same line whether it has a room
// or none, and no room is named or counted.
func TestLobbyBanApprovalText(t *testing.T) {
	ctx := context.Background()
	d, lobby, room, bea, _ := newDoorRoomFixture(t)
	ops, err := d.srv.store.CreateChannel(ctx, "ops")
	if err != nil {
		t.Fatal(err)
	}
	empty, err := d.srv.store.CreateChannel(ctx, "porch")
	if err != nil {
		t.Fatal(err)
	}
	openForRooms(t, d.authFixture, empty)
	const reaches = "Also:       this channel is a lobby, so the ban also removes the member from the temporary rooms started from it and ends their voice there.\n"
	for _, tt := range []struct {
		name string
		ch   store.Channel
		also string
	}{{"an ordinary channel", ops, ""}, {"a lobby with a room", lobby, reaches}, {"a lobby without one", empty, reaches}} {
		t.Run(tt.name, func(t *testing.T) {
			id := d.submitGated(t, submitBody(schema.AdminActionBanChannelMember, &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: tt.ch.ID}, fmt.Sprintf(`{"principal_id":%d}`, bea.ID), "spam"))
			a, err := d.srv.store.ApprovalByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			var action schema.AdminActionV1
			if err := json.Unmarshal(a.Payload.Data, &action); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("Requested by AI administrator \"helper\" (agent #%d) over REST at %s.\n", d.agent.ID, action.RequestedAt.Time().UTC().Format(time.RFC3339)) +
				"Action:     ban_channel_member\n" +
				fmt.Sprintf("Will run:   PUT /v1/channels/%s/bans/%d\n", tt.ch.Name, bea.ID) +
				fmt.Sprintf("Target:     channel #%d %q\n", tt.ch.ID, tt.ch.Name) +
				fmt.Sprintf("Member:     principal #%d \"bea\"\n", bea.ID) +
				fmt.Sprintf("Parameters: {\"principal_id\":%d}\n", bea.ID) +
				tt.also +
				"The agent's stated reason: \"spam\"\n" +
				fmt.Sprintf("If approved, conchd runs exactly this action once, as agent #%d, within 24h0m0s of the decision. Nothing else runs.", d.agent.ID)
			if a.Body != want {
				t.Errorf("body:\n%s\nwant:\n%s", a.Body, want)
			}
			if strings.Contains(a.Title+a.Body, room.Name) {
				t.Error("the request names the room")
			}
		})
	}
}

// TestDoorLobbyBanFullChain is the approval-path chain (CLAUDE.md rule 3) of a
// ban on a lobby through the admin door (issue #3235):
//
//	request -> notify -> resolve -> run -> out of the lobby and its room -> audit
//
// bea is in the lobby and in alice's invite-only room. Nothing happens to her
// before the run, and alice stays in both.
func TestDoorLobbyBanFullChain(t *testing.T) {
	ctx := context.Background()
	d, lobby, room, bea, _ := newDoorRoomFixture(t)
	in := func(p store.Principal) [2]bool {
		return [2]bool{d.isMember(t, lobby.ID, p.ID), d.isMember(t, room.ID, p.ID)}
	}
	both, neither := [2]bool{true, true}, [2]bool{}

	id := d.submitGated(t, submitBody(schema.AdminActionBanChannelMember, &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: lobby.ID}, fmt.Sprintf(`{"principal_id":%d}`, bea.ID), ""))
	d.waitNtfy(t, 1, "the approval request")
	a, err := d.srv.store.ApprovalByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.Body, "removes the member from the temporary rooms started from it") {
		t.Errorf("the decider is not told of the rooms:\n%s", a.Body)
	}
	if rec := d.run(t, id, d.agentTok); rec.Code != http.StatusConflict {
		t.Errorf("run before the decision = %d %s", rec.Code, rec.Body)
	}
	d.decide(t, id, "run")
	d.waitNtfy(t, 2, "the resolution")
	if got := in(bea); got != both {
		t.Fatalf("before the run bea is in the lobby and the room = %v", got)
	}
	if res := decodeBody[schema.AdminActionResultV1](t, d.run(t, id, d.agentTok)); res.HTTPStatus != http.StatusNoContent {
		t.Fatalf("run = %+v %s", res, res.Result)
	}
	if got := in(bea); got != neither {
		t.Errorf("after the run bea is in the lobby and the room = %v", got)
	}
	if got := in(d.alice); got != both {
		t.Errorf("after the run alice is in the lobby and the room = %v", got)
	}

	approval, hall, den := fmt.Sprintf(" approval:%d ", id), fmt.Sprintf(" channel:%d ", lobby.ID), fmt.Sprintf(" channel:%d ", room.ID)
	var chain []string
	for _, e := range d.audit(t) {
		switch {
		case " "+e.Subject+" " == approval, (e.Action == store.AuditChannelBanAdded || e.Action == store.AuditMemberRemoved) && e.Detail == fmt.Sprintf("principal=%d", bea.ID):
			chain = append(chain, e.Action+" "+e.Subject+" "+e.Actor)
		}
	}
	agent, root := principalActorOf(d.agent.ID), principalActorOf(d.root.ID)
	want := []string{
		store.AuditApprovalCreated + approval + agent,
		store.AuditAdminActionRequested + approval + agent,
		"notify_sent" + approval + "system",
		store.AuditAdminActionRefused + approval + agent,
		store.AuditDecisionCast + approval + root,
		store.AuditApprovalResolved + approval + "system",
		"notify_sent" + approval + "system",
		store.AuditChannelBanAdded + hall + agent,
		store.AuditMemberRemoved + hall + agent,
		store.AuditMemberRemoved + den + agent,
		store.AuditAdminActionRan + approval + agent,
	}
	if !slices.Equal(chain, want) {
		t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
	}
}

// TestAppliedScopeRequestRefusesARoomOverREST: an approved scope request whose
// channel is a room when it is applied is 409 with its access_denied row, and
// writes no manifest.
func TestAppliedScopeRequestRefusesARoomOverREST(t *testing.T) {
	f := newScopeChain(t)
	held := f.held(t, f.manifest(f.c))
	if rec := f.decideAs(t, f.ritaTok, held.ApprovalID, "approve"); rec.Code/100 != 2 {
		t.Fatalf("decide = %d %s", rec.Code, rec.Body)
	}
	if _, err := f.db.Exec("UPDATE channels SET temporary = 1 WHERE id = ?", f.c.ID); err != nil {
		t.Fatal(err)
	}
	assertErrorBody(t, f.apply(t, f.sponsorTok, held.ID), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
	var rows int
	for _, e := range f.auditOf(t, "access_denied") {
		if strings.Contains(e.Detail, fmt.Sprintf("target=channel:%d reason=%s", f.c.ID, schema.ErrorCodeTemporaryRoomNotAllowed)) {
			rows++
		}
	}
	if rows != 1 {
		t.Errorf("%d access_denied rows of the room, want 1", rows)
	}
	if m, err := f.srv.store.AgentManifestByPrincipal(context.Background(), f.scout.ID); err == nil {
		t.Errorf("the refused apply wrote %+v", m)
	}
}

// TestRoomRemovalEndsMedia: whoever a ban on the lobby or a switch to
// member-visible takes out of a room loses their media and their sockets there
// before the answer: ann's share is stopped, her LiveKit participant is gone,
// and a new session is refused. ann2, who is in the room too, stays.
func TestRoomRemovalEndsMedia(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(t *testing.T, f *presenceFixture)
	}{
		{"a ban on the lobby", func(t *testing.T, f *presenceFixture) {
			if res := f.callREST(t, "PUT", fmt.Sprintf("/v1/channels/ops2/bans/%d", f.ids["ann"]), f.rootTok, ""); res.status != http.StatusNoContent {
				t.Fatalf("ban = %d %s", res.status, res.body)
			}
		}},
		{"the switch back, after a ban", func(t *testing.T, f *presenceFixture) {
			// A ban on the lobby whose cleanup of the room never ran.
			if _, err := openTestDB(t, f.srv).Exec("INSERT INTO channel_bans (channel_id, principal_id, created_by, created_at) VALUES (?, ?, ?, 5)", f.ops2.ID, f.ids["ann"], f.ids["root"]); err != nil {
				t.Fatal(err)
			}
			if res := f.callREST(t, "PUT", putRoomPath(f.ops.ID), f.tokens["ann2"], `{"access":"member_visible"}`); res.status != http.StatusOK {
				t.Fatalf("switch = %d %s", res.status, res.body)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newShareFixture(t)
			ctx := context.Background()
			// ops becomes ann2's invite-only room, started from ops2.
			if _, err := f.srv.store.SetChannelMemberManages(ctx, "system", f.ops.ID, f.ids["ann2"], true); err != nil {
				t.Fatal(err)
			}
			if _, err := openTestDB(t, f.srv).Exec("UPDATE channels SET temporary = 1, visibility = 'private', capacity = 25, lobby_id = ?, room_owner_id = ? WHERE id = ?", f.ops2.ID, f.ids["ann2"], f.ops.ID); err != nil {
				t.Fatal(err)
			}
			base := wsTestServer(t, f.srv)
			conn, _, err := dialVoice(t, base, "ops", f.tokens["ann"])
			if err != nil {
				t.Fatal(err)
			}
			readPresence(t, conn)
			f.mustClaim(t, "ann")

			tt.do(t, f)

			if f.granted(t, room, "ann") || f.lk.in(room, f.identity("ann")) {
				t.Error("ann is still in the LiveKit room when the answer comes")
			}
			if in, err := f.srv.store.IsChannelMember(ctx, f.ops.ID, f.ids["ann"]); err != nil || in {
				t.Errorf("ann in the room = %v, %v", in, err)
			}
			if in, err := f.srv.store.IsChannelMember(ctx, f.ops.ID, f.ids["ann2"]); err != nil || !in {
				t.Errorf("ann2 in the room = %v, %v", in, err)
			}
			if ce := expectCloseError(t, conn); ce.Reason != "no longer a member of this channel" {
				t.Errorf("ann's socket closed with %q", ce.Reason)
			}
			if res := f.session(t, "ann", "ops"); res.status/100 == 2 {
				t.Errorf("ann got a new session: %d", res.status)
			}
			var stopped bool
			for _, row := range f.shareRows(t) {
				stopped = stopped || strings.Contains(row, "stopped")
			}
			if !stopped {
				t.Errorf("no row of the share's end: %q", f.shareRows(t))
			}
		})
	}
}

// TestTemporaryRoomAccessFullChain is the approval-path chain of issue #3235
// (CLAUDE.md rule 3), over REST and against a real ntfy endpoint:
//
//	request -> notify -> refuse the room's owner -> resolve -> audit
//
// alice's room is switched to invite-only and she adds bea, whom she may know.
// bea then raises an approval in ops, an ordinary channel. Neither the switch
// nor the add gives anyone in the room a say there: alice, a member of ops
// without can_decide, is refused, and so is cleo, whom alice added and who is
// not in ops. The owner, who holds can_decide in ops and is not in the room,
// resolves it. An approval raised in the room itself is refused throughout.
func TestTemporaryRoomAccessFullChain(t *testing.T) {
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
	person := func(name string) (store.Principal, string) {
		t.Helper()
		p, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok := mustCredential(t, d.authFixture, p.ID, nil)
		return p, tok
	}
	bea, beaTok := person("bea")
	cleo, cleoTok := person("cleo")
	yes, no := true, false
	for _, m := range []struct {
		ch, who int64
		decide  *bool
	}{{lobby.ID, d.alice.ID, &no}, {lobby.ID, bea.ID, &no}, {lobby.ID, cleo.ID, &no}, {ops.ID, d.alice.ID, &no}, {ops.ID, bea.ID, &no}, {ops.ID, d.root.ID, &yes}} {
		if _, err := d.srv.store.PutChannelMember(ctx, "system", m.ch, m.who, 0, m.decide); err != nil {
			t.Fatal(err)
		}
	}

	room := startRoom(t, d.authFixture, d.aliceTok, "lounge", `{"name":"den"}`)
	if rec := d.do(t, "PUT", putRoomPath(room.ID), d.aliceTok, `{"access":"invite_only"}`); rec.Code != http.StatusOK {
		t.Fatalf("switch = %d %s", rec.Code, rec.Body)
	}
	for _, p := range []store.Principal{bea, cleo} {
		if rec := d.do(t, "POST", "/v1/channels/den/members", d.aliceTok, fmt.Sprintf(`{"id":%d}`, p.ID)); rec.Code != http.StatusCreated {
			t.Fatalf("alice adds %s = %d %s", p.Name, rec.Code, rec.Body)
		}
	}

	// Request and notify. In the room itself there is no request to make.
	body := func(channelID int64) string {
		return string(mustJSONString(schema.CreateApprovalRequestV1{RequesterID: bea.ID, ChannelID: channelID, Title: "Ship it", Body: "now",
			Options: []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}}, Deadline: schema.NewTimestamp(time.Now().Add(time.Hour)), Quorum: 1}))
	}
	assertErrorBody(t, d.do(t, "POST", "/v1/approvals", beaTok, body(room.ID)), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
	rec := d.do(t, "POST", "/v1/approvals", beaTok, body(ops.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("raise = %d %s", rec.Code, rec.Body)
	}
	id := decodeBody[schema.CreateApprovalResponseV1](t, rec).Approval.ID
	d.waitNtfy(t, 1, "the approval request")

	// Refuse the room's people.
	decide := func(tok string) *httptest.ResponseRecorder {
		return d.do(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", id), tok, `{"option_id":"yes","reason":"mine"}`)
	}
	assertErrorBody(t, decide(d.aliceTok), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	if rec := decide(cleoTok); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("cleo decides = %d %s", rec.Code, rec.Body)
	}
	d.stillPending(t, id)

	// Resolve, by someone who is not in the room.
	if d.isMember(t, room.ID, d.root.ID) {
		t.Fatal("the decider is in the room")
	}
	d.decide(t, id, "yes")
	d.waitNtfy(t, 2, "the resolution")

	// Audit, in order.
	watched := map[string]bool{schema.AuditActionTemporaryRoomCreated: true, schema.AuditActionTemporaryRoomAccessChanged: true,
		store.AuditApprovalCreated: true, "notify_sent": true, store.AuditDecisionCast: true, store.AuditApprovalResolved: true}
	var chain []string
	for _, e := range d.audit(t) {
		if watched[e.Action] || (e.Action == store.AuditMemberAdded && e.Subject == fmt.Sprintf("channel:%d", room.ID)) {
			chain = append(chain, e.Action+" "+e.Subject+" "+e.Actor)
		}
	}
	alice, root := principalActorOf(d.alice.ID), principalActorOf(d.root.ID)
	c, a := fmt.Sprintf(" channel:%d ", room.ID), fmt.Sprintf(" approval:%d ", id)
	want := []string{
		schema.AuditActionTemporaryRoomCreated + c + alice,
		store.AuditMemberAdded + c + alice,
		schema.AuditActionTemporaryRoomAccessChanged + c + alice,
		store.AuditMemberAdded + c + alice,
		store.AuditMemberAdded + c + alice,
		store.AuditApprovalCreated + a + principalActorOf(bea.ID),
		"notify_sent" + a + "system",
		store.AuditDecisionCast + a + root,
		store.AuditApprovalResolved + a + "system",
		"notify_sent" + a + "system",
	}
	if !slices.Equal(chain, want) {
		t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
	}
}
