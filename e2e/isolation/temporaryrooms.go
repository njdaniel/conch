package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/pkg/schema"
)

// The temporary-room rows (Permissions V2 B3, issues #3234 to #3237; design 03
// §6.3 to §6.5):
// what the owner of a room is refused on the lobby, on another lobby, on a
// permanent channel, on somebody else's room, on the community, and on the
// people in their own room who stand above them. And who gets into a room
// (B3f, issue #3235; §6.4): what an outsider is told of an invite-only room,
// before and after a switch, and what a ban reaches. An agent (B4, issue
// #3249): who adds one, and what being in a room gives it. And who owns one next
// (B3h, issue #3237; §6.5), with a LiveKit and people who talk and go.
//
// The world: hall, a lobby that mara manages; annex, a second lobby; yard, a
// permanent channel; rook, who owns den (invite-only), and wren, who owns loft
// (anyone may join). rook is a plain member of everything but den. The server's
// owner is in den and loft.
//
// Everything goes through the API.

// roomsWorld is the world above.
type roomsWorld struct {
	hall, annex, yard          string
	hallID, annexID, yardID    int64
	den, loft                  schema.ChannelV0
	rook, wren, mara, stranger *member
	owner                      int64
}

func (w *world) buildRoomsWorld() (*roomsWorld, error) {
	rw := &roomsWorld{}
	tag := newTag(w.tag, w.btag, w.ptag, w.qtag)
	name := func(s string) string { return "room-" + tag + "-" + s }
	var who schema.WhoAmIResponseV1
	if err := w.op.call(http.MethodGet, "/v1/whoami", nil, &who); err != nil {
		return nil, err
	}
	rw.owner = who.ID
	if err := w.op.call(http.MethodPut, "/v1/temporary-rooms/settings", schema.PutTemporaryRoomSettingsRequestV1{Enabled: ptr(true), GraceSeconds: ptr(int64(schema.MaxTemporaryRoomGraceSeconds))}, nil); err != nil {
		return nil, fmt.Errorf("turn temporary rooms on: %w", err)
	}
	public := schema.ChannelPublic
	for _, c := range []struct {
		name  *string
		id    *int64
		label string
		lobby bool
	}{{&rw.hall, &rw.hallID, "hall", true}, {&rw.annex, &rw.annexID, "annex", true}, {&rw.yard, &rw.yardID, "yard", false}} {
		var made schema.CreateChannelResponse
		if err := w.op.call(http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: name(c.label)}, &made); err != nil {
			return nil, err
		}
		*c.name, *c.id = made.Channel.Name, made.Channel.ID
		req := schema.ChannelSettingsRequestV1{Visibility: &public}
		if c.lobby {
			req.TemporaryRoomLobby = ptr(true)
		}
		if err := w.op.call(http.MethodPut, "/v1/channels/"+itoa(*c.id)+"/settings", req, nil); err != nil {
			return nil, fmt.Errorf("the settings of %s: %w", *c.name, err)
		}
	}
	for _, p := range []struct {
		m     **member
		label string
	}{{&rw.rook, "rook"}, {&rw.wren, "wren"}, {&rw.mara, "mara"}, {&rw.stranger, "stranger"}} {
		m, err := w.newPerson(name(p.label), rw.hall)
		if err != nil {
			return nil, err
		}
		*p.m = m
		for _, channel := range []string{rw.annex, rw.yard} {
			if err := w.op.call(http.MethodPut, "/v1/channels/"+channel+"/members/"+itoa(m.id), nil, nil); err != nil {
				return nil, err
			}
		}
	}
	return rw, w.op.call(http.MethodPut, "/v1/channels/"+rw.hall+"/members/"+itoa(rw.mara.id), schema.PutChannelMemberRequestV1{Manages: ptr(true)}, nil)
}

// startRooms makes den and loft and lets in who is in them.
func (w *world) startRooms(rw *roomsWorld) error {
	for _, r := range []struct {
		m    *member
		req  schema.CreateTemporaryRoomRequestV1
		room *schema.ChannelV0
	}{{rw.rook, schema.CreateTemporaryRoomRequestV1{Access: schema.TemporaryRoomInviteOnly}, &rw.den}, {rw.wren, schema.CreateTemporaryRoomRequestV1{}, &rw.loft}} {
		var made schema.CreateChannelResponseV1
		if err := r.m.api.call(http.MethodPost, "/v1/channels/"+url.PathEscape(rw.hall)+"/temporary-rooms", r.req, &made); err != nil {
			return fmt.Errorf("%s's room: %w", r.m.name, err)
		}
		if !made.Channel.Temporary || made.Channel.RoomOwnerID != r.m.id {
			return fmt.Errorf("%s's room is %+v", r.m.name, made.Channel)
		}
		*r.room = made.Channel
	}
	own := schema.PutChannelMemberRequestV1{ConfirmOperatorStanding: true}
	for _, m := range []struct {
		as   api
		room schema.ChannelV0
		id   int64
		body any
	}{{w.op, rw.den, rw.owner, own}, {rw.rook.api, rw.den, rw.wren.id, nil}, {w.op, rw.loft, rw.owner, own}, {rw.wren.api, rw.loft, rw.rook.id, nil}} {
		if err := m.as.call(http.MethodPut, "/v1/channels/"+url.PathEscape(m.room.Name)+"/members/"+itoa(m.id), m.body, nil); err != nil {
			return fmt.Errorf("let %d into %s: %w", m.id, m.room.Name, err)
		}
	}
	return nil
}

// roomRow is one request of rook's and the refusal it gets.
type roomRow struct {
	what, method, path string
	body               any
	status             int
	code               string
}

// temporaryRoomRows is what a room's owner is refused.
func temporaryRoomRows(rw *roomsWorld) []roomRow {
	const forbidden = "forbidden"
	no, yes := false, true
	private := schema.ChannelPrivate
	wren, owner := itoa(rw.wren.id), itoa(rw.owner)
	den, loft := "/v1/channels/"+itoa(rw.den.ID), "/v1/channels/"+itoa(rw.loft.ID)
	byName := func(name string) string { return "/v1/channels/" + url.PathEscape(name) }
	rows := []roomRow{
		// The community.
		{"turns the feature off", http.MethodPut, "/v1/temporary-rooms/settings", schema.PutTemporaryRoomSettingsRequestV1{Enabled: &no}, 403, forbidden},
		{"makes their room a default channel", http.MethodPut, den + "/settings", schema.ChannelSettingsRequestV1{Default: &yes}, 403, forbidden},
		{"archives their room", http.MethodPut, den + "/settings", schema.ChannelSettingsRequestV1{Archived: &yes}, 403, forbidden},
		// The people above them, and the rights nobody has, in their room.
		{"removes the server's owner from their room", http.MethodDelete, byName(rw.den.Name) + "/members/" + owner, nil, 403, forbidden},
		{"bans the server's owner from their room", http.MethodPut, byName(rw.den.Name) + "/bans/" + owner, nil, 403, forbidden},
		{"stops the owner's voice in their room", http.MethodDelete, byName(rw.den.Name) + "/voice/participants/" + owner, nil, 403, forbidden},
		{"mutes the server's owner in their room", http.MethodPut, byName(rw.den.Name) + "/voice/participants/" + owner + "/mute", nil, 403, forbidden},
		{"lets a member of their room decide", http.MethodPut, byName(rw.den.Name) + "/members/" + wren, schema.PutChannelMemberRequestV1{CanDecide: &yes}, 403, forbidden},
		{"makes a member of their room a manager", http.MethodPut, byName(rw.den.Name) + "/members/" + wren, schema.PutChannelMemberRequestV1{Manages: &yes}, 403, forbidden},
		// They do not say who owns it next, nor who owns another.
		{"gives their room away", http.MethodPut, "/v1/temporary-rooms/" + itoa(rw.den.ID) + "/owner", schema.PutTemporaryRoomOwnerRequestV1{PrincipalID: rw.wren.id}, 403, forbidden},
		{"makes themselves the owner of another room", http.MethodPut, "/v1/temporary-rooms/" + itoa(rw.loft.ID) + "/owner", schema.PutTemporaryRoomOwnerRequestV1{PrincipalID: rw.rook.id}, 403, forbidden},
		// Somebody else's room.
		{"changes another room", http.MethodPut, "/v1/temporary-rooms/" + itoa(rw.loft.ID), schema.PutTemporaryRoomRequestV1{Capacity: ptr(int64(2))}, 403, forbidden},
		{"ends another room", http.MethodDelete, "/v1/temporary-rooms/" + itoa(rw.loft.ID), nil, 403, forbidden},
		{"reads another room as a closed one", http.MethodGet, "/v1/temporary-rooms/" + itoa(rw.loft.ID) + "/messages", nil, 403, forbidden},
		{"archives another room", http.MethodPut, loft + "/settings", schema.ChannelSettingsRequestV1{Archived: &yes}, 403, forbidden},
	}
	// Their own lobby, the other lobby, a permanent channel and the other
	// room, each with the acts of a channel's manager.
	for _, c := range []struct {
		what, name string
		id         int64
		room       bool
	}{{"their lobby", rw.hall, rw.hallID, false}, {"another lobby", rw.annex, rw.annexID, false}, {"a permanent channel", rw.yard, rw.yardID, false}, {"another room", rw.loft.Name, rw.loft.ID, true}} {
		rows = append(rows,
			roomRow{"removes a member of " + c.what, http.MethodDelete, byName(c.name) + "/members/" + wren, nil, 403, forbidden},
			roomRow{"bans a member of " + c.what, http.MethodPut, byName(c.name) + "/bans/" + wren, nil, 403, forbidden},
			roomRow{"reads the bans of " + c.what, http.MethodGet, byName(c.name) + "/bans", nil, 403, forbidden},
			roomRow{"stops a voice in " + c.what, http.MethodDelete, byName(c.name) + "/voice/participants/" + wren, nil, 403, forbidden},
			roomRow{"mutes a member of " + c.what, http.MethodPut, byName(c.name) + "/voice/participants/" + wren + "/mute", nil, 403, forbidden},
			roomRow{"lifts a mute in " + c.what, http.MethodDelete, byName(c.name) + "/voice/participants/" + wren + "/mute", nil, 403, forbidden},
			roomRow{"reads the mutes of " + c.what, http.MethodGet, byName(c.name) + "/voice/mutes", nil, 403, forbidden},
			roomRow{"lets a member of " + c.what + " decide", http.MethodPut, byName(c.name) + "/members/" + wren, schema.PutChannelMemberRequestV1{CanDecide: &yes}, 403, forbidden},
			roomRow{"makes " + c.what + " private", http.MethodPut, "/v1/channels/" + itoa(c.id) + "/settings", schema.ChannelSettingsRequestV1{Visibility: &private}, 403, forbidden},
		)
		if !c.room {
			rows = append(rows,
				roomRow{"renames " + c.what, http.MethodPut, "/v1/channels/" + itoa(c.id) + "/name", schema.RenameChannelRequestV1{From: c.name, Name: "rooks-now"}, 403, forbidden},
				roomRow{"unmarks " + c.what, http.MethodPut, "/v1/channels/" + itoa(c.id) + "/settings", schema.ChannelSettingsRequestV1{TemporaryRoomLobby: &no}, 403, forbidden})
		}
	}
	return rows
}

// talk puts m in room's voice and returns LiveKit's name of the room and the
// participant, whom LiveKit lists by then.
func (w *world) talk(m *member, room schema.ChannelV0) (string, *lkit.Headless, error) {
	s, err := w.session(m, url.PathEscape(room.Name))
	if err != nil {
		return "", nil, err
	}
	voice := s.Rooms[0].Room
	hl, err := w.h.kit.StartHeadless(w.lk.lkBin, w.lk.ogg, w.lk.hostPort(), s.Rooms[0].Token)
	if err != nil {
		return "", nil, err
	}
	return voice, hl, waitFor("LiveKit to list "+m.name+" in "+room.Name, 60*time.Second, func() (bool, string) {
		ok, _, saw := w.lk.has(voice, m.id)
		return ok, saw
	})
}

// joinDen puts rook and wren in den's voice and returns LiveKit's name of it.
func (w *world) joinDen(rw *roomsWorld) (voice string, err error) {
	for _, m := range []*member{rw.rook, rw.wren} {
		if voice, _, err = w.talk(m, rw.den); err != nil {
			return "", err
		}
	}
	return voice, nil
}

// loftIs checks that loft is principal want's, 0 for nobody's, as the server's
// owner, who is in it, sees it.
func (w *world) loftIs(rw *roomsWorld, when string, want int64) error {
	var list schema.ListChannelsResponse
	if err := w.op.call(http.MethodGet, "/v1/channels", nil, &list); err != nil {
		return err
	}
	for _, ch := range list.Channels {
		if ch.ID != rw.loft.ID {
			continue
		}
		if ch.RoomOwnerID != want {
			return fmt.Errorf("%s: loft is %d's, want %d's", when, ch.RoomOwnerID, want)
		}
		return nil
	}
	return fmt.Errorf("%s: loft is not among the channels of the server's owner", when)
}

// ownershipRows is who owns loft after wren, against a real LiveKit (issue
// #3237): wren, pia and quinn talk in it, in that order, and wren's client is
// killed. After the grace period loft is pia's, and it stays hers when wren is
// back. A ban from the lobby takes it from pia at once and gives it to quinn.
func (w *world) ownershipRows(rw *roomsWorld) error {
	const grace = 3 * time.Second
	if err := w.op.call(http.MethodPut, "/v1/temporary-rooms/settings", schema.PutTemporaryRoomSettingsRequestV1{GraceSeconds: ptr(int64(grace / time.Second))}, nil); err != nil {
		return err
	}
	people := []*member{rw.wren}
	for _, label := range []string{"pia", "quinn"} {
		m, err := w.newPerson(rw.hall+"-"+label, rw.hall)
		if err != nil {
			return err
		}
		if err := m.api.call(http.MethodPost, "/v1/temporary-rooms/"+itoa(rw.loft.ID)+"/join", nil, nil); err != nil {
			return fmt.Errorf("%s joins loft: %w", label, err)
		}
		people = append(people, m)
	}
	wren, pia, quinn := people[0], people[1], people[2]
	var owners *lkit.Headless
	voice := ""
	for _, m := range people {
		at, hl, err := w.talk(m, rw.loft)
		if err != nil {
			return err
		}
		if voice = at; m == wren {
			owners = hl
		}
		// LiveKit's join times have whole seconds in some of its answers.
		time.Sleep(1100 * time.Millisecond)
	}
	if err := w.loftIs(rw, "while its owner talks", wren.id); err != nil {
		return err
	}
	owners.Stop()
	left := time.Now()
	if err := waitFor("LiveKit to let wren go", 60*time.Second, func() (bool, string) { return w.lk.gone(voice, wren.id) }); err != nil {
		return err
	}
	if err := waitFor("loft to be passed on", 45*time.Second, func() (bool, string) {
		err := w.loftIs(rw, "with its owner's client killed", pia.id)
		return err == nil, fmt.Sprint(err)
	}); err != nil {
		return err
	}
	took := time.Since(left)
	if took < grace {
		return fmt.Errorf("loft was passed on %s after its owner's client was killed; the grace period is %s", took, grace)
	}
	// Back, wren is an ordinary participant, and is refused an owner's act.
	if _, _, err := w.talk(wren, rw.loft); err != nil {
		return err
	}
	time.Sleep(2 * grace)
	if err := w.loftIs(rw, "with its first owner back", pia.id); err != nil {
		return err
	}
	// The standing went with the room: pia mutes and wren does not, and like
	// any owner she adds no agent (issues #3607 and #3662).
	bot, err := w.newAgent(w.bName("loft-bot"), w.b)
	if err != nil {
		return err
	}
	if err := w.op.call(http.MethodPut, "/v1/channels/"+url.PathEscape(rw.hall)+"/members/"+itoa(bot.id), schema.PutChannelMemberRequestV1{CanDecide: ptr(false)}, nil); err != nil {
		return err
	}
	loft := "/v1/channels/" + url.PathEscape(rw.loft.Name)
	mute := loft + "/voice/participants/" + itoa(quinn.id) + "/mute"
	for _, r := range []struct {
		as *member
		roomRow
	}{
		{wren, roomRow{"a former owner changes the room", http.MethodPut, "/v1/temporary-rooms/" + itoa(rw.loft.ID), schema.PutTemporaryRoomRequestV1{Capacity: ptr(int64(9))}, http.StatusForbidden, ""}},
		{wren, roomRow{"a former owner mutes somebody", http.MethodPut, mute, nil, http.StatusForbidden, ""}},
		{pia, roomRow{"the new owner mutes somebody", http.MethodPut, mute, nil, http.StatusNoContent, ""}},
		{wren, roomRow{"a former owner lifts a mute", http.MethodDelete, mute, nil, http.StatusForbidden, ""}},
		{pia, roomRow{"the new owner lifts a mute", http.MethodDelete, mute, nil, http.StatusNoContent, ""}},
		{pia, roomRow{"the new owner adds an agent", http.MethodPut, loft + "/members/" + itoa(bot.id), nil, http.StatusConflict, ""}},
	} {
		status, body, err := r.as.api.do(r.method, r.path, r.body)
		if err != nil {
			return err
		}
		if status != r.status {
			return fmt.Errorf("%s = %d %s, want %d", r.what, status, body, r.status)
		}
	}
	if err := w.op.call(http.MethodPut, "/v1/channels/"+url.PathEscape(rw.hall)+"/bans/"+itoa(pia.id), nil, nil); err != nil {
		return err
	}
	if err := w.loftIs(rw, "at once, with its owner banned from the lobby", quinn.id); err != nil {
		return err
	}
	w.h.say("ok   a temporary room whose owner's client died while two others talked: %s after that it was the one's who joined first (grace period %s), it did not go back when the owner did, and a ban from the lobby passed it on at once", took.Round(100*time.Millisecond), grace)
	return nil
}

// temporaryRoomPhase runs the rows and answers how many there were.
func (w *world) temporaryRoomPhase() (int, error) {
	rw, err := w.buildRoomsWorld()
	if err != nil {
		return 0, fmt.Errorf("the rooms' world: %w", err)
	}
	var doc schema.PermissionsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/permissions", nil, &doc); err != nil {
		return 0, err
	}
	n := 0
	refused := func(m *member, r roomRow) error {
		n++
		status, body, err := m.api.do(r.method, r.path, r.body)
		if err != nil {
			return fmt.Errorf("%s: %w", r.what, err)
		}
		e, derr := errorOf(body)
		if status != r.status || derr != nil || e.Code != r.code {
			return fmt.Errorf("%s: %s %s = %d %s, want %d %s", r.what, r.method, r.path, status, body, r.status, r.code)
		}
		return nil
	}
	// The member's cell is off by default.
	create := roomRow{"a member without create_temporary_rooms starts a room", http.MethodPost, "/v1/channels/" + rw.hall + "/temporary-rooms", schema.CreateTemporaryRoomRequestV1{}, 403, schema.ErrorCodePermissionDenied}
	if err := refused(rw.rook, create); err != nil {
		return n, err
	}
	if err := w.setCells(schema.PermissionRoleMember, true, schema.PermCreateTemporaryRooms); err != nil {
		return n, fmt.Errorf("let members start rooms: %w", err)
	}
	if w.lk == nil {
		// Without LiveKit there is no room to try the rest on.
		create.what, create.status, create.code = "starts a room on a server without voice", http.StatusServiceUnavailable, schema.ErrorCodeVoiceNotConfigured
		if err := refused(rw.rook, create); err != nil {
			return n, err
		}
		w.h.say("     skipped, no LiveKit in this run: the temporary rooms, which a server without voice does not start")
		if err := w.op.call(http.MethodPut, "/v1/temporary-rooms/settings", schema.PutTemporaryRoomSettingsRequestV1{Enabled: ptr(false)}, nil); err != nil {
			return n, err
		}
		if err := w.setCells(schema.PermissionRoleMember, false, schema.PermCreateTemporaryRooms); err != nil {
			return n, err
		}
		return n, w.setRoomCell(doc)
	}
	if err := w.startRooms(rw); err != nil {
		return n, fmt.Errorf("start the rooms: %w", err)
	}
	n += 6

	// rook does own den, so what follows is refused for its target.
	n++
	status, body, err := rw.rook.api.do(http.MethodPut, "/v1/temporary-rooms/"+itoa(rw.den.ID), schema.PutTemporaryRoomRequestV1{Capacity: ptr(int64(5))})
	if err != nil {
		return n, err
	}
	var changed schema.ChannelSettingsResponseV1
	if status != http.StatusOK || json.Unmarshal(body, &changed) != nil || changed.Channel.Capacity != 5 || changed.Channel.RoomOwnerID != rw.rook.id {
		return n, fmt.Errorf("rook sets their own room's capacity = %d %s", status, body)
	}
	for _, r := range temporaryRoomRows(rw) {
		if err := refused(rw.rook, r); err != nil {
			return n, fmt.Errorf("a room's owner %w", err)
		}
	}

	// To those who are not in den it does not exist, the manager of its lobby
	// included, whose acts there are to stop a voice and to mute one.
	lobbyActs := []string{"stops a voice in den", "mutes wren in den", "lifts wren's mute in den", "reads den's mutes"}
	for _, m := range []*member{rw.stranger, rw.mara} {
		for _, r := range []roomRow{
			{what: "reads den's members", method: http.MethodGet, path: "/v1/channels/%s/members"},
			{what: "reads den", method: http.MethodGet, path: "/v2/channels/%s/messages"},
			{what: "removes rook from den", method: http.MethodDelete, path: "/v1/channels/%s/members/" + itoa(rw.rook.id)},
			{what: "bans rook from den", method: http.MethodPut, path: "/v1/channels/%s/bans/" + itoa(rw.rook.id)},
			{what: "stops a voice in den", method: http.MethodDelete, path: "/v1/channels/%s/voice/participants/" + itoa(rw.wren.id)},
			{what: "mutes wren in den", method: http.MethodPut, path: "/v1/channels/%s/voice/participants/" + itoa(rw.wren.id) + "/mute"},
			{what: "lifts wren's mute in den", method: http.MethodDelete, path: "/v1/channels/%s/voice/participants/" + itoa(rw.wren.id) + "/mute"},
			{what: "reads den's mutes", method: http.MethodGet, path: "/v1/channels/%s/voice/mutes"},
			{what: "puts themselves in den", method: http.MethodPut, path: "/v1/channels/%s/members/" + itoa(m.id)},
		} {
			if m == rw.mara && slices.Contains(lobbyActs, r.what) {
				continue
			}
			n++
			s1, b1, err := m.api.do(r.method, fmt.Sprintf(r.path, url.PathEscape(rw.den.Name)), nil)
			if err != nil {
				return n, err
			}
			s2, b2, err := m.api.do(r.method, fmt.Sprintf(r.path, w.ghost().name), nil)
			if err != nil {
				return n, err
			}
			if err := sameAnswer(m.name+" "+r.what, s1, b1, s2, b2); err != nil {
				return n, err
			}
			if s1 != http.StatusNotFound {
				return n, fmt.Errorf("%s %s = %d %s, want 404", m.name, r.what, s1, b1)
			}
		}
	}

	// The lobby's manager and the room's owner do mute wren there (issue
	// #3607), and either lifts what the other made.
	mute, list := "/v1/channels/"+url.PathEscape(rw.den.Name)+"/voice/participants/"+itoa(rw.wren.id)+"/mute", "/v1/channels/"+url.PathEscape(rw.den.Name)+"/voice/mutes"
	for _, by := range [][2]*member{{rw.mara, rw.rook}, {rw.rook, rw.mara}} {
		n++
		var mutes schema.ListChannelVoiceMutesResponseV1
		if err := by[0].api.call(http.MethodPut, mute, nil, nil); err != nil {
			return n, fmt.Errorf("%s mutes wren in den: %w", by[0].name, err)
		}
		if err := by[1].api.call(http.MethodGet, list, nil, &mutes); err != nil {
			return n, err
		}
		if len(mutes.Mutes) != 1 || mutes.Mutes[0].PrincipalID != rw.wren.id || mutes.Mutes[0].CreatedBy != by[0].id {
			return n, fmt.Errorf("%s reads den's mutes as %+v, want wren's by %s", by[1].name, mutes, by[0].name)
		}
		if err := by[1].api.call(http.MethodDelete, mute, nil, nil); err != nil {
			return n, fmt.Errorf("%s lifts wren's mute in den: %w", by[1].name, err)
		}
	}

	more, err := w.roomAccessRows(rw)
	n += more
	if err != nil {
		return n, err
	}

	more, err = w.roomAgentRows(rw)
	n += more
	if err != nil {
		return n, fmt.Errorf("an agent and the rooms: %w", err)
	}

	// With a LiveKit, rook and wren talk in den when he ends it.
	voice := ""
	if w.lk != nil {
		if voice, err = w.joinDen(rw); err != nil {
			return n, err
		}
	}
	// rook ends den. After that it is a stranger's to him: he reads neither it
	// nor the read that is for moderators, and he cannot open it again.
	n++
	if status, body, err = rw.rook.api.do(http.MethodDelete, "/v1/temporary-rooms/"+itoa(rw.den.ID), nil); err != nil {
		return n, err
	}
	if status != http.StatusNoContent {
		return n, fmt.Errorf("rook ends their own room = %d %s", status, body)
	}
	if voice != "" {
		for _, m := range []*member{rw.rook, rw.wren} {
			if err := waitFor("LiveKit to let "+m.name+" go from the room that ended", 10*time.Second, func() (bool, string) { return w.lk.gone(voice, m.id) }); err != nil {
				return n, err
			}
		}
		w.h.say("ok   a temporary room its owner ended while two people talked in it: LiveKit let both go")
	}
	for _, r := range []roomRow{
		{"reads the room they ended", http.MethodGet, "/v2/channels/" + url.PathEscape(rw.den.Name) + "/messages", nil, 404, "channel_not_found"},
		{"reads the room they ended as a moderator", http.MethodGet, "/v1/temporary-rooms/" + itoa(rw.den.ID) + "/messages", nil, 403, "forbidden"},
		{"opens the room they ended", http.MethodPut, "/v1/channels/" + itoa(rw.den.ID) + "/settings", schema.ChannelSettingsRequestV1{Archived: ptr(false)}, 403, "forbidden"},
	} {
		if err := refused(rw.rook, r); err != nil {
			return n, fmt.Errorf("a closed room's owner %w", err)
		}
	}

	if w.lk != nil {
		if err := w.ownershipRows(rw); err != nil {
			return n, err
		}
	}

	// The cell that lets members start rooms, cut, takes loft from its owner in
	// the same write, and nobody else in it holds the permission either.
	n++
	if err := w.setCells(schema.PermissionRoleMember, false, schema.PermCreateTemporaryRooms); err != nil {
		return n, err
	}
	if err := w.loftIs(rw, "a room whose owner lost create_temporary_rooms", 0); err != nil {
		return n, err
	}

	// Leave the server as it was: the feature off, which closes the other room,
	// and the member's cell as it stood.
	if err := w.op.call(http.MethodPut, "/v1/temporary-rooms/settings", schema.PutTemporaryRoomSettingsRequestV1{Enabled: ptr(false)}, nil); err != nil {
		return n, err
	}
	if err := refused(rw.wren, roomRow{"reads the room the switch closed", http.MethodGet, "/v2/channels/" + url.PathEscape(rw.loft.Name) + "/messages", nil, 404, "channel_not_found"}); err != nil {
		return n, fmt.Errorf("another closed room's owner %w", err)
	}
	create.what, create.status, create.code = "starts a room with the feature off", 409, schema.ErrorCodeTemporaryRoomsOff
	if err := refused(&member{name: "the owner", api: w.op}, create); err != nil {
		return n, err
	}
	return n, w.setRoomCell(doc)
}

// setRoomCell puts the member's cell of create_temporary_rooms, which is off
// now, back as doc has it.
func (w *world) setRoomCell(doc schema.PermissionsResponseV1) error {
	for _, row := range doc.Rows {
		if row.Permission == schema.PermCreateTemporaryRooms && row.Member {
			return w.setCells(schema.PermissionRoleMember, true, schema.PermCreateTemporaryRooms)
		}
	}
	return nil
}

// roomAgentRows is an agent and the two rooms (issue #3249): it is in the
// lobby, whose voice grants it holds, and they are all it can ever hold in a
// room. No server lets an agent into voice yet (agentVoiceReady in
// internal/server/agent_voice.go), so its join and its voice are refused here,
// and the change that removes that constant turns those rows into what the
// lobby's grants give. It answers how many requests it made.
func (w *world) roomAgentRows(rw *roomsWorld) (int, error) {
	n := 0
	agent, err := w.newAgent(w.bName("room-agent"), w.b)
	if err != nil {
		return n, err
	}
	if err := w.op.call(http.MethodPut, "/v1/channels/"+url.PathEscape(rw.hall)+"/members/"+itoa(agent.id), nil, nil); err != nil {
		return n, err
	}
	manifest := func(channelID int64) roomRow {
		return roomRow{"puts voice grants in a manifest", http.MethodPut, "/v1/principals/" + itoa(agent.id) + "/manifest", schema.PutAgentManifestRequestV1{
			DisplayName: agent.name, Tier: schema.AgentTierA,
			Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityVoiceJoin, schema.CapabilitySessionsManage, schema.CapabilityRunsManage, schema.CapabilityChannelsJoinPublic},
			Channels: []schema.ChannelGrant{{ChannelID: channelID, Permissions: []schema.ChannelPermission{
				schema.ChannelPermissionRead, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk}}},
		}, 409, schema.ErrorCodeTemporaryRoomNotAllowed}
	}
	want := func(m *member, r roomRow) ([]byte, error) {
		n++
		status, body, err := m.api.do(r.method, r.path, r.body)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", m.name, r.what, err)
		}
		if status != r.status {
			return nil, fmt.Errorf("%s %s = %d %s, want %d", m.name, r.what, status, w.h.redact(string(body)), r.status)
		}
		if r.code != "" {
			if e, derr := errorOf(body); derr != nil || e.Code != r.code {
				return nil, fmt.Errorf("%s %s = %d %s, want %s", m.name, r.what, status, w.h.redact(string(body)), r.code)
			}
		}
		return body, nil
	}
	owner := &member{name: "the owner", api: w.op}
	lobby := manifest(rw.hallID)
	lobby.status, lobby.code = 200, ""
	loft, den := "/v1/channels/"+url.PathEscape(rw.loft.Name), "/v1/channels/"+url.PathEscape(rw.den.Name)
	add := func(what, room string, status int, code string) roomRow {
		return roomRow{what, http.MethodPut, room + "/members/" + itoa(agent.id), schema.PutChannelMemberRequestV1{CanDecide: ptr(false)}, status, code}
	}
	byOwner := func(r roomRow) roomRow { r.body = nil; return r }
	const refused = schema.ErrorCodeTemporaryRoomNotAllowed
	for _, s := range []struct {
		as *member
		roomRow
	}{
		// A grant is on a lasting channel: the lobby's, never the room's.
		{owner, manifest(rw.loft.ID)},
		{owner, manifest(rw.den.ID)},
		{owner, lobby},
		// Nobody adds an agent to a room anyone may join, and a room's owner
		// adds none to either.
		{owner, add("adds an agent to a member-visible room", loft, 409, refused)},
		{rw.wren, byOwner(add("adds an agent to their member-visible room", loft, 409, refused))},
		{rw.rook, byOwner(add("adds an agent to their invite-only room", den, 409, refused))},
	} {
		if _, err := want(s.as, s.roomRow); err != nil {
			return n, err
		}
	}

	// From outside, a room anyone may join, one nobody sees and none at all are
	// the same.
	ghost := w.ghost()
	outside := func(what, method string, path func(room string, id int64) string, body func(room string) any, status int) error {
		none, err := want(agent, roomRow{what + " that was never made", method, path(ghost.name, ghost.id), body(ghost.name), status, ""})
		if err != nil {
			return err
		}
		for _, room := range []schema.ChannelV0{rw.loft, rw.den} {
			got, err := want(agent, roomRow{what, method, path(url.PathEscape(room.Name), room.ID), body(room.Name), status, ""})
			if err != nil {
				return err
			}
			if err := sameAnswer(agent.name+" "+what, status, got, status, none); err != nil {
				return err
			}
		}
		return nil
	}
	empty := func(string) any { return nil }
	var session schema.SessionV1
	if err := agent.api.call(http.MethodPost, "/v1/sessions", schema.CreateSessionRequestV1{Client: "isolation"}, &session); err != nil {
		return n, fmt.Errorf("the agent's session: %w", err)
	}
	runs := func(string, int64) string { return "/v1/sessions/" + itoa(session.ID) + "/runs" }
	run := func(room string) any { return schema.CreateRunRequestV1{Channel: room, Task: "t"} }
	leave := func(room string, _ int64) string { return "/v1/channels/" + room + "/leave" }
	for _, err := range []error{
		outside("joins a room", http.MethodPost, func(_ string, id int64) string { return "/v1/temporary-rooms/" + itoa(id) + "/join" }, empty, 403),
		outside("asks for a room's voice", http.MethodPost, func(room string, _ int64) string { return "/v1/channels/" + room + "/voice/session" }, empty, 404),
		outside("reads a room", http.MethodGet, func(room string, _ int64) string { return "/v2/channels/" + room + "/messages" }, empty, 404),
		outside("starts a run in a room", http.MethodPost, runs, run, 404),
		outside("leaves a room", http.MethodPost, leave, empty, 404),
	} {
		if err != nil {
			return n, err
		}
	}

	// The channel directory (issue #3664): an agent finds a room there only when
	// it could join it, which none can yet, whether it is in the lobby or not.
	outsider, err := w.newAgent(w.bName("lobby-stranger"), w.b)
	if err != nil {
		return n, err
	}
	if err := w.op.call(http.MethodPut, "/v1/principals/"+itoa(outsider.id)+"/manifest", schema.PutAgentManifestRequestV1{
		DisplayName: outsider.name, Tier: schema.AgentTierA, Capabilities: []schema.Capability{schema.CapabilityChannelsJoinPublic},
		Channels: []schema.ChannelGrant{}}, nil); err != nil {
		return n, fmt.Errorf("give an agent the channel directory: %w", err)
	}
	listed := func(m *member, rooms ...int64) error {
		n++
		var doc schema.ChannelDirectoryResponseV1
		if err := m.api.call(http.MethodGet, "/v1/directory/channels", nil, &doc); err != nil {
			return fmt.Errorf("%s reads the channel directory: %w", m.name, err)
		}
		got, lobby := []int64{}, false
		for _, ch := range doc.Channels {
			lobby = lobby || ch.ID == rw.hallID
			if ch.Temporary {
				got = append(got, ch.ID)
			}
		}
		if !lobby || !slices.Equal(got, rooms) {
			return fmt.Errorf("%s is listed the rooms %v and the lobby %v, want %v and the lobby", m.name, got, lobby, rooms)
		}
		return nil
	}
	for _, m := range []*member{agent, outsider} {
		if err := listed(m); err != nil {
			return n, err
		}
	}

	// A holder of manage_channels puts it in the invite-only one. There it has
	// no voice while no agent has, no run, and no word in the chat, for which
	// nothing can be granted.
	if err := w.op.call(http.MethodPut, den+"/members/"+itoa(agent.id), schema.PutChannelMemberRequestV1{CanDecide: ptr(false)}, nil); err != nil {
		return n, fmt.Errorf("the server's owner adds an agent to an invite-only room: %w", err)
	}
	n++
	for _, r := range []roomRow{
		{"asks for the voice of the room it is in", http.MethodPost, den + "/voice/session", nil, 403, "forbidden"},
		{"reads the voice of the room it is in", http.MethodGet, den + "/voice", nil, 403, "forbidden"},
		{"starts a run in the room it is in", http.MethodPost, runs("", 0), run(rw.den.Name), 404, "channel_not_found"},
		{"reads the room it is in", http.MethodGet, "/v2/channels/" + url.PathEscape(rw.den.Name) + "/messages", nil, 403, "forbidden"},
	} {
		if _, err := want(agent, r); err != nil {
			return n, err
		}
	}
	if err := listed(agent, rw.den.ID); err != nil {
		return n, fmt.Errorf("in a room: %w", err)
	}

	// Without the grant for a leave it always may leave the room it is in, and
	// any other room is still the same as none (issue #3662).
	lobby.body = withoutCapability(lobby.body.(schema.PutAgentManifestRequestV1), schema.CapabilityChannelsJoinPublic)
	if _, err := want(owner, lobby); err != nil {
		return n, err
	}
	if _, err := want(agent, roomRow{"leaves the room it is in", http.MethodPost, den + "/leave", nil, 204, ""}); err != nil {
		return n, err
	}
	if err := outside("leaves a room, without the grant,", http.MethodPost, leave, empty, 403); err != nil {
		return n, err
	}
	return n, w.agentVoiceDenied(agent, "POST /v1/channels/{channel}/voice/session")
}

// roomAccessRows is who gets into loft, which anyone may join until wren, its
// owner, switches it (issue #3235). It answers how many requests it made.
func (w *world) roomAccessRows(rw *roomsWorld) (int, error) {
	n := 0
	loft, byID := "/v1/channels/"+url.PathEscape(rw.loft.Name), "/v1/temporary-rooms/"+itoa(rw.loft.ID)
	want := func(m *member, r roomRow) error {
		n++
		status, body, err := m.api.do(r.method, r.path, r.body)
		if err != nil {
			return fmt.Errorf("%s: %w", r.what, err)
		}
		if status != r.status {
			return fmt.Errorf("%s %s: %s %s = %d %s, want %d", m.name, r.what, r.method, r.path, status, body, r.status)
		}
		if r.code != "" {
			if e, derr := errorOf(body); derr != nil || e.Code != r.code {
				return fmt.Errorf("%s %s: %s %s = %d %s, want %s", m.name, r.what, r.method, r.path, status, body, r.code)
			}
		}
		return nil
	}
	owner := &member{name: "the owner", api: w.op}
	voice := func(on bool) roomRow {
		return roomRow{"switches a voice", http.MethodPut, "/v1/principals/" + itoa(rw.stranger.id) + "/voice-permission", schema.VoicePermissionRequestV1{VoiceAllowed: on}, 200, ""}
	}
	access := func(to schema.TemporaryRoomAccess, status int, code string) roomRow {
		return roomRow{"switches loft to " + string(to), http.MethodPut, byID, schema.PutTemporaryRoomRequestV1{Access: &to}, status, code}
	}
	join := func(what string, status int, code string) roomRow {
		return roomRow{what, http.MethodPost, byID + "/join", nil, status, code}
	}
	stranger := itoa(rw.stranger.id)
	type step struct {
		as *member
		roomRow
	}
	run := func(steps []step) error {
		for _, s := range steps {
			if err := want(s.as, s.roomRow); err != nil {
				return err
			}
		}
		return nil
	}
	if err := run([]step{
		{owner, voice(false)},
		{rw.stranger, join("a member stopped from using voice joins a room", 403, schema.ErrorCodePermissionDenied)},
		{rw.wren, roomRow{"adds a member stopped from using voice", http.MethodPut, loft + "/members/" + stranger, nil, 404, "principal_not_found"}},
		{owner, voice(true)},
		{rw.stranger, roomRow{"joins loft as an ordinary channel", http.MethodPost, loft + "/join", nil, 409, schema.ErrorCodeTemporaryRoomNotAllowed}},
		// In the room but not its owner; and the lobby's manager outside it.
		{rw.rook, access(schema.TemporaryRoomInviteOnly, 403, "forbidden")},
		{rw.mara, access(schema.TemporaryRoomInviteOnly, 404, "channel_not_found")},
		{rw.mara, roomRow{"puts themselves in loft", http.MethodPut, loft + "/members/" + itoa(rw.mara.id), nil, 404, "channel_not_found"}},
		{rw.wren, access(schema.TemporaryRoomInviteOnly, 200, "")},
	}); err != nil {
		return n, err
	}

	// Switched: to whoever is not in loft it is not there any more. Its
	// existence, its members and its contents are the answers of no room.
	ghost := w.ghost()
	for _, m := range []*member{rw.stranger, rw.mara} {
		for _, r := range []roomRow{
			{what: "joins loft", method: http.MethodPost, path: byID + "/join"},
			{what: "switches loft back", method: http.MethodPut, path: byID, body: schema.PutTemporaryRoomRequestV1{Access: ptr(schema.TemporaryRoomMemberVisible)}},
			{what: "joins loft by name", method: http.MethodPost, path: loft + "/join"},
			{what: "leaves loft", method: http.MethodPost, path: loft + "/leave"},
			{what: "reads loft's members", method: http.MethodGet, path: loft + "/members"},
			{what: "puts themselves in loft", method: http.MethodPut, path: loft + "/members/" + itoa(m.id)},
			{what: "reads loft's bans", method: http.MethodGet, path: loft + "/bans"},
			{what: "reads loft", method: http.MethodGet, path: "/v2/channels/" + url.PathEscape(rw.loft.Name) + "/messages"},
			{what: "sees who is in loft's voice", method: http.MethodGet, path: loft + "/voice"},
		} {
			n++
			s1, b1, err := m.api.do(r.method, r.path, r.body)
			if err != nil {
				return n, err
			}
			ghostPath := strings.Replace(strings.Replace(r.path, "/temporary-rooms/"+itoa(rw.loft.ID), "/temporary-rooms/"+itoa(ghost.id), 1), "/"+url.PathEscape(rw.loft.Name)+"/", "/"+ghost.name+"/", 1)
			s2, b2, err := m.api.do(r.method, ghostPath, r.body)
			if err != nil {
				return n, err
			}
			if err := sameAnswer(m.name+" "+r.what, s1, b1, s2, b2); err != nil {
				return n, err
			}
			if s1 != http.StatusNotFound {
				return n, fmt.Errorf("%s %s = %d %s, want 404", m.name, r.what, s1, b1)
			}
		}
		n++
		var listed schema.ChannelDirectoryResponseV1
		if err := m.api.call(http.MethodGet, "/v1/directory/channels", nil, &listed); err != nil {
			return n, err
		}
		for _, ch := range listed.Channels {
			if ch.ID == rw.loft.ID {
				return n, fmt.Errorf("%s still sees loft in the channel directory", m.name)
			}
		}
	}

	// Open again, a ban on the lobby reaches it, and one on the room does not
	// reach the lobby.
	hall := "/v1/channels/" + url.PathEscape(rw.hall)
	return n, run([]step{
		{rw.wren, access(schema.TemporaryRoomMemberVisible, 200, "")},
		{rw.stranger, join("joins loft", 201, "")},
		{owner, roomRow{"bans the stranger from the lobby", http.MethodPut, hall + "/bans/" + stranger, nil, 204, ""}},
		{rw.stranger, roomRow{"reads loft after a ban on its lobby", http.MethodGet, loft + "/members", nil, 404, "channel_not_found"}},
		{rw.stranger, join("joins loft after a ban on its lobby", 403, schema.ErrorCodeChannelNotJoinable)},
		{rw.wren, roomRow{"adds someone banned from the lobby", http.MethodPut, loft + "/members/" + stranger, nil, 404, "principal_not_found"}},
		{rw.wren, roomRow{"bans rook from loft", http.MethodPut, loft + "/bans/" + itoa(rw.rook.id), nil, 204, ""}},
		{rw.rook, roomRow{"reads loft after a ban on it", http.MethodGet, loft + "/members", nil, 404, "channel_not_found"}},
		{rw.rook, roomRow{"reads the lobby after a ban on a room", http.MethodGet, hall + "/members", nil, 200, ""}},
	})
}

// withoutCapability is m without the capability c.
func withoutCapability(m schema.PutAgentManifestRequestV1, c schema.Capability) schema.PutAgentManifestRequestV1 {
	m.Capabilities = slices.DeleteFunc(slices.Clone(m.Capabilities), func(have schema.Capability) bool { return have == c })
	return m
}
