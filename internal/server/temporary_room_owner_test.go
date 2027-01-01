package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3237 (Permissions V2 B3h): who owns a temporary room after its
// creation, as the voice poller and the routes decide it.

// ownerFixture is a closeFixture with more people: ann, who starts den, ann2,
// cat and mo are in the lobby (ops2) and may start rooms, and mo manages it.
type ownerFixture struct {
	*closeFixture
	ch   store.Channel
	room string // LiveKit's name of den, once somebody has a session
}

func newOwnerFixture(t *testing.T, inRoom ...string) *ownerFixture {
	t.Helper()
	return ownerFixtureOf(t, newCloseFixture(t), inRoom...)
}

func ownerFixtureOf(t *testing.T, c *closeFixture, inRoom ...string) *ownerFixture {
	t.Helper()
	ctx := context.Background()
	f := &ownerFixture{closeFixture: c}
	no, yes := false, true
	for _, name := range []string{"cat", "mo"} {
		p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := f.srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		f.tokens[name], f.ids[name] = tok, p.ID
	}
	for _, name := range []string{"ann", "ann2", "cat", "mo"} {
		if _, err := f.srv.store.PutChannelMember(ctx, "system", f.ops2.ID, f.ids[name], 0, &no); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.srv.store.SetChannelMemberManages(ctx, "system", f.ops2.ID, f.ids["mo"], yes); err != nil {
		t.Fatal(err)
	}
	f.ch = f.start(t, "ann", "den", inRoom...)
	f.room, _ = f.session(t, "ann", f.ch)
	return f
}

// talking is who is in den's voice as LiveKit tells it, by the second of each
// one's connection, 0 for a connection LiveKit gives no time.
func (f *ownerFixture) talking(at map[string]int64) {
	var in []fakeParticipant
	for who, sec := range at {
		in = append(in, fakeParticipant{identity: f.identity(who), joinedMs: sec * 1000})
	}
	f.lk.setRoom(f.room, in...)
}

func (f *ownerFixture) owner(t *testing.T) string {
	t.Helper()
	ch, err := f.srv.store.ChannelByID(context.Background(), f.ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	for name, id := range f.ids {
		if id == ch.RoomOwnerID {
			return name
		}
	}
	return ""
}

func (f *ownerFixture) wantOwner(t *testing.T, who, when string) {
	t.Helper()
	if got := f.owner(t); got != who {
		t.Fatalf("%s: den is %q's, want %q's", when, got, who)
	}
}

// changes is the audited changes of den's owner: from, to and reason.
func (f *ownerFixture) changes(t *testing.T) []string {
	t.Helper()
	name := func(field string) string {
		for name, id := range f.ids {
			if field == principalActorOf(id) {
				return name
			}
		}
		return field
	}
	out := []string{}
	for _, ev := range f.auditOf(t, schema.AuditActionTemporaryRoomOwnerChanged) {
		var from, to, reason string
		if _, err := fmt.Sscanf(ev.Detail, "from=%s to=%s reason=%s", &from, &to, &reason); err != nil || ev.Subject != fmt.Sprintf("channel:%d", f.ch.ID) {
			t.Fatalf("audit row %+v, %v", ev, err)
		}
		out = append(out, name(from)+" "+name(to)+" "+reason)
	}
	return out
}

func (f *ownerFixture) wantChanges(t *testing.T, want ...string) {
	t.Helper()
	if got := f.changes(t); !slices.Equal(got, append([]string{}, want...)) {
		t.Errorf("changes of owner = %q, want %q", got, want)
	}
}

// TestTemporaryRoomPassesOn: den passes on when its owner was out of it for the
// grace period while others stayed, by LiveKit's order, and never back by
// itself.
func TestTemporaryRoomPassesOn(t *testing.T) {
	t.Run("after the grace period, to the first who joined", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2", "cat")
		// cat came before ann2, and has the higher id.
		f.talking(map[string]int64{"ann": 5, "cat": 10, "ann2": 20})
		for range 5 {
			f.after(testGrace)
		}
		f.wantOwner(t, "ann", "while she talks")
		f.talking(map[string]int64{"cat": 10, "ann2": 20})
		f.after(time.Second) // seen gone
		f.after(testGrace - time.Millisecond)
		f.wantOwner(t, "ann", "before the grace period is over")
		f.after(time.Millisecond)
		f.wantOwner(t, "cat", "after it")
		f.talking(map[string]int64{"ann": 5, "cat": 10, "ann2": 20})
		for range 5 {
			f.after(testGrace)
		}
		f.wantOwner(t, "cat", "with ann back")
		f.wantChanges(t, "ann cat owner_left")
		// ann is an ordinary participant, so she may have it as anyone may.
		f.talking(map[string]int64{"ann": 5, "ann2": 20})
		f.after(time.Second)
		f.after(testGrace)
		f.wantOwner(t, "ann", "cat being gone, by the ordinary order")
	})
	t.Run("a connection without a time is last", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2", "cat")
		// conchd first saw ann2 long before cat joined.
		f.talking(map[string]int64{"ann": 5, "ann2": 0})
		f.after(testGrace)
		f.talking(map[string]int64{"ann2": 0, "cat": f.clock.Now().Add(time.Hour).Unix()})
		f.after(time.Second)
		f.after(testGrace)
		f.wantOwner(t, "cat", "LiveKit gave no time for ann2")
	})
	t.Run("back in time", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2")
		f.talking(map[string]int64{"ann": 5, "ann2": 20})
		f.after(time.Second)
		for range 4 {
			f.talking(map[string]int64{"ann2": 20})
			f.after(time.Second)
			f.after(testGrace - time.Second)
			f.talking(map[string]int64{"ann": 30, "ann2": 20})
			f.after(time.Second)
		}
		f.wantOwner(t, "ann", "never gone for the whole period")
		f.wantChanges(t)
	})
	t.Run("nobody left", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2")
		f.talking(map[string]int64{"ann": 5})
		f.after(time.Second)
		f.talking(nil)
		f.after(time.Second)
		f.after(testGrace)
		f.wantClosed(t, f.ch, schema.TemporaryRoomCloseEmpty, f.room)
		f.wantChanges(t)
	})
	t.Run("only an agent left", func(t *testing.T) {
		f := newOwnerFixture(t)
		f.lk.setKeepAfterRemove(true)
		f.talking(map[string]int64{"ann": 5, "robo": 6})
		f.after(time.Second)
		f.talking(map[string]int64{"robo": 6})
		f.after(time.Second)
		f.after(testGrace)
		f.wantClosed(t, f.ch, schema.TemporaryRoomCloseEmpty, f.room)
		f.wantChanges(t)
	})
	t.Run("an owner who was given a session is on their way", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2")
		f.talking(map[string]int64{"ann2": 20})
		f.after(time.Second)
		f.after(testGrace - 2*time.Second)
		if _, code := f.session(t, "ann", f.ch); code >= 300 {
			t.Fatalf("session = %d", code)
		}
		f.after(3 * time.Second)
		f.wantOwner(t, "ann", "on her way")
		f.after(roomArrivalTime)
		f.wantOwner(t, "ann2", "she never came")
	})
	t.Run("who started it, with a short grace period, before they connect", func(t *testing.T) {
		f := &ownerFixture{closeFixture: newCloseFixture(t)}
		one := int64(1)
		if _, err := f.srv.store.PutTemporaryRoomSettings(context.Background(), "system", f.root.ID, schema.PutTemporaryRoomSettingsRequestV1{GraceSeconds: &one}, time.Now()); err != nil {
			t.Fatal(err)
		}
		f.ch = f.start(t, "ann", "den", "ann2")
		f.room = f.connect(t, "ann2", f.ch)
		f.after(time.Second)
		f.after(5 * time.Second)
		f.wantOwner(t, "ann", "she has not had the time to connect")
		f.after(roomArrivalTime)
		f.wantOwner(t, "ann2", "she never came")
	})
	t.Run("one who may not have it, then one who may", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2", "cat")
		// Out of the lobby, ann2 stays in the room and may not own it.
		if _, err := f.srv.store.RemoveChannelMember(context.Background(), "system", f.ops2.ID, f.ids["ann2"]); err != nil {
			t.Fatal(err)
		}
		f.talking(map[string]int64{"ann2": 20})
		f.after(time.Second)
		f.after(testGrace)
		f.wantOwner(t, "", "with nobody who may")
		f.after(testGrace)
		f.wantOwner(t, "", "still nobody")
		f.talking(map[string]int64{"ann2": 20, "cat": 90})
		f.after(time.Second)
		f.wantOwner(t, "cat", "at the pass that sees cat")
		f.wantChanges(t, "ann none none_eligible", "none cat filled")
	})
	t.Run("someone in it who may again", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2")
		letMembersMakeRooms(t, f.authFixture, false)
		f.talking(map[string]int64{"ann": 5, "ann2": 20})
		f.after(time.Second)
		f.wantOwner(t, "", "the cell is off")
		letMembersMakeRooms(t, f.authFixture, true)
		f.after(roomFillRetry)
		f.wantOwner(t, "ann2", "the cell is on again, and ann had it last")
	})
}

// TestAgentsNeverOwnARoom: an agent that is in a room by the lobby's grants
// (issue #3249) is passed over however long it has been there, by every way a
// room changes hands, and it is nobody a room could pass on to: with only
// agents left a room is empty, and it stays its owner's until it closes.
func TestAgentsNeverOwnARoom(t *testing.T) {
	setup := func(t *testing.T) *ownerFixture {
		t.Helper()
		a := newAgentRoomFixture(t)
		f := ownerFixtureOf(t, a.closeFixture, "ann2")
		a.mustJoin(t, f.ch)
		for _, who := range []string{"robo", "ann2"} {
			if room, code := f.session(t, who, f.ch); room != f.room {
				t.Fatalf("session of %s = %q, %d", who, room, code)
			}
		}
		// robo came first, before the owner.
		f.talking(map[string]int64{"robo": 1, "ann": 5, "ann2": 20})
		f.after(time.Second)
		return f
	}
	hasRobo := func(t *testing.T, f *ownerFixture) {
		t.Helper()
		if !f.lk.in(f.room, f.identity("robo")) {
			t.Error("robo is out of the room's voice")
		}
	}
	t.Run("the earliest-joined agent is skipped", func(t *testing.T) {
		f := setup(t)
		f.talking(map[string]int64{"robo": 1, "ann2": 20})
		f.after(time.Second)
		f.after(testGrace)
		f.wantOwner(t, "ann2", "ann being gone")
		f.wantChanges(t, "ann ann2 owner_left")
		hasRobo(t, f)
	})
	t.Run("by a ban too", func(t *testing.T) {
		f := setup(t)
		if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/ops2/bans/%d", f.ids["ann"]), f.rootTok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("ban = %d %s", rec.Code, rec.Body)
		}
		// The ban gave the room a new voice room (docs/design/moderation.md
		// §6), so LiveKit's old one is not looked at.
		f.wantOwner(t, "ann2", "ann being banned")
	})
	t.Run("nor by hand", func(t *testing.T) {
		f := setup(t)
		put := func(id int64) string {
			rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/temporary-rooms/%d/owner", f.ch.ID), f.tokens["mo"], fmt.Sprintf(`{"principal_id":%d}`, id))
			return fmt.Sprint(rec.Code, rec.Body)
		}
		if robo, nobody := put(f.ids["robo"]), put(987654); robo != nobody || !strings.HasPrefix(robo, "409") {
			t.Errorf("robo as the owner = %s, nobody = %s", robo, nobody)
		}
		f.wantOwner(t, "ann", "after it")
		f.wantChanges(t)
	})
	t.Run("a room without an owner waits for a person", func(t *testing.T) {
		f := setup(t)
		letMembersMakeRooms(t, f.authFixture, false)
		f.wantOwner(t, "", "the cell is off")
		letMembersMakeRooms(t, f.authFixture, true)
		f.talking(map[string]int64{"robo": 1})
		f.after(roomFillRetry)
		f.after(roomFillRetry)
		f.wantOwner(t, "", "with only robo there")
		f.talking(map[string]int64{"robo": 1, "ann2": 90})
		f.after(time.Second)
		f.wantOwner(t, "ann2", "with ann2 back")
		f.wantChanges(t, "ann none none_eligible", "none ann2 filled")
	})
	// robo's sponsor owns the room. Gone, they leave neither: robo is paused,
	// which ends its voice, and the room is the next person's, not robo's.
	t.Run("nor with its sponsor gone", func(t *testing.T) {
		f := setup(t)
		f.addPerson(t, "sponsor", true)
		ctx := context.Background()
		if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops2.ID, f.ids["sponsor"], 0); err != nil {
			t.Fatal(err)
		}
		f.sponsoredBy(t, "sponsor")
		if rec := f.do(t, http.MethodPost, putRoomPath(f.ch.ID)+"/join", f.tokens["sponsor"], ""); rec.Code != http.StatusCreated {
			t.Fatalf("join = %d %s", rec.Code, rec.Body)
		}
		f.session(t, "sponsor", f.ch)
		f.talking(map[string]int64{"robo": 1, "sponsor": 10, "ann2": 20})
		f.after(time.Second)
		if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/temporary-rooms/%d/owner", f.ch.ID), f.tokens["mo"], fmt.Sprintf(`{"principal_id":%d}`, f.ids["sponsor"])); rec.Code != http.StatusNoContent {
			t.Fatalf("owner = %d %s", rec.Code, rec.Body)
		}
		f.wantOwner(t, "sponsor", "named by hand")
		if _, err := f.srv.store.DisablePrincipal(ctx, principalActorOf(f.root.ID), f.ids["sponsor"]); err != nil {
			t.Fatal(err)
		}
		f.wantOwner(t, "ann2", "the sponsor being disabled")
		f.wantChanges(t, "ann sponsor reassigned", "sponsor ann2 owner_ineligible")
		if robo, err := f.srv.store.PrincipalByID(ctx, f.ids["robo"]); err != nil || robo.DisabledAt == nil {
			t.Errorf("robo = %+v, %v; want it paused", robo, err)
		}
		f.after(time.Second)
		if f.lk.in(f.room, f.identity("robo")) {
			t.Error("robo is still in the room's voice")
		}
	})
	t.Run("only agents left", func(t *testing.T) {
		f := setup(t)
		f.talking(map[string]int64{"robo": 1, "ann2": 20})
		f.after(time.Second)
		f.after(testGrace - 2*time.Second)
		f.talking(map[string]int64{"robo": 1})
		f.after(time.Second)
		// ann was out for the grace period, and robo is all that is left.
		f.after(5 * time.Second)
		f.wantOwner(t, "ann", "with nobody it could pass on to")
		hasRobo(t, f)
		f.talking(map[string]int64{"robo": 1, "ann": 99})
		f.after(time.Second)
		f.wantOwner(t, "ann", "back in time")
		f.talking(map[string]int64{"robo": 1})
		f.after(time.Second)
		f.after(testGrace)
		f.wantClosed(t, f.ch, schema.TemporaryRoomCloseEmpty, f.room)
		f.wantChanges(t)
	})
}

// TestNewRoomOwnerMutes: who may mute in a room goes with the room (issue
// #3607, docs/design/moderation.md §12.2). The new owner may, the former one
// may not any more, and a mute the new owner has stays and is not theirs to
// lift.
func TestNewRoomOwnerMutes(t *testing.T) {
	for _, tt := range []struct {
		name string
		take func(t *testing.T, f *ownerFixture)
	}{
		{"by the grace period", func(_ *testing.T, f *ownerFixture) {
			f.talking(map[string]int64{"ann2": 20, "cat": 30})
			f.after(time.Second)
			f.after(testGrace)
		}},
		{"by hand", func(t *testing.T, f *ownerFixture) {
			if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/temporary-rooms/%d/owner", f.ch.ID), f.tokens["mo"], fmt.Sprintf(`{"principal_id":%d}`, f.ids["ann2"])); rec.Code != http.StatusNoContent {
				t.Fatalf("owner = %d %s", rec.Code, rec.Body)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newOwnerFixture(t, "ann2", "cat")
			f.talking(map[string]int64{"ann": 5, "ann2": 20, "cat": 30})
			f.after(time.Second)
			call := func(as, method, target string, want int) {
				t.Helper()
				if res := f.callREST(t, method, mutePath("den", f.ids[target]), f.tokens[as], ""); res.status != want {
					t.Errorf("%s: %s mute of %s = %d %s, want %d", as, method, target, res.status, res.body, want)
				}
			}
			const mute, lift = http.MethodPut, http.MethodDelete
			call("ann2", mute, "cat", 403)
			call("ann", mute, "cat", 204)
			call("ann", mute, "ann2", 204)
			f.requireMic(t, "muted by the owner", f.room, "ann2", false)
			tt.take(t, f)
			f.wantOwner(t, "ann2", "after it")
			f.after(testPassGap)
			f.requireMic(t, "owning the room", f.room, "ann2", false)

			call("ann2", lift, "ann2", 403)
			call("ann2", lift, "cat", 204)
			call("ann2", mute, "cat", 204)
			for _, target := range []string{"ann", "ann2", "cat"} {
				call("ann", mute, target, 403)
				call("ann", lift, target, 403)
			}
			if res := f.callREST(t, http.MethodGet, "/v1/channels/den/voice/mutes", f.tokens["ann"], ""); res.status != 403 {
				t.Errorf("the former owner reads the mutes: %d %s", res.status, res.body)
			}
			f.requireMic(t, "after all that", f.room, "ann2", false)
			call("mo", lift, "ann2", 204)
			f.requireMic(t, "lifted by the lobby's manager", f.room, "ann2", true)
			want := []string{"ann muted cat", "ann muted ann2", "ann2 unmuted cat", "ann2 muted cat", "mo unmuted ann2"}
			if got := f.muteRowsOf(t); !slices.Equal(got, want) {
				t.Errorf("rows = %q, want %q", got, want)
			}
		})
	}
}

// TestTemporaryRoomOwnerOutage: when LiveKit does not say who is in the room,
// no owner is found away and nobody is given a room, however long it lasts;
// the grace period starts again with the first whole answer.
func TestTemporaryRoomOwnerOutage(t *testing.T) {
	for _, tt := range []struct {
		name       string
		fail, mend func(f *ownerFixture)
	}{
		{"LiveKit does not answer",
			func(f *ownerFixture) { f.lk.setListStatus(http.StatusInternalServerError) },
			func(f *ownerFixture) { f.lk.setListStatus(0) }},
		{"LiveKit answers for another room only",
			func(f *ownerFixture) {
				f.lk.config(func(l *scriptedLiveKit) { l.listFail = map[string]bool{f.room: true} })
			},
			func(f *ownerFixture) { f.lk.config(func(l *scriptedLiveKit) { l.listFail = nil }) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newOwnerFixture(t, "ann2")
			// An ordinary room in use, which LiveKit goes on answering for.
			f.lk.setRoom(f.inUse(t, f.ops), fakeParticipant{identity: f.identity("cat"), joinedMs: 1_000})
			f.talking(map[string]int64{"ann": 5, "ann2": 20})
			f.after(time.Second)
			f.talking(map[string]int64{"ann2": 20})
			f.after(time.Second)
			f.after(testGrace / 2)
			tt.fail(f)
			for range 5 {
				f.after(testGrace)
			}
			f.wantOwner(t, "ann", "nobody knew who was in it")
			tt.mend(f)
			f.after(testGrace) // the first whole answer
			f.after(testGrace - time.Second)
			f.wantOwner(t, "ann", "the grace period started again")
			f.after(time.Second)
			f.wantOwner(t, "ann2", "after it")
		})
	}
	t.Run("the store cannot name the owners", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2")
		f.talking(map[string]int64{"ann2": 20})
		f.p.roomOwners = func(context.Context, []int64) (map[int64]int64, error) { return nil, fmt.Errorf("boom") }
		for range 5 {
			f.after(testGrace)
		}
		f.wantOwner(t, "ann", "nothing was read")
		f.p.roomOwners = f.srv.store.RoomOwners
		f.after(testGrace)
		f.after(testGrace)
		f.wantOwner(t, "ann2", "read again")
	})
	// A downgrade is at once whatever LiveKit says. With nobody known to be
	// there the room has no owner until LiveKit answers.
	t.Run("a downgrade meanwhile", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2")
		f.talking(map[string]int64{"ann": 5, "ann2": 20})
		f.after(time.Second)
		f.lk.setListStatus(http.StatusInternalServerError)
		f.after(time.Second)
		f.after(testGrace)
		if _, err := f.srv.store.BanChannelMember(context.Background(), "system", f.ops2.ID, f.ids["ann"], f.root.ID); err != nil {
			t.Fatal(err)
		}
		f.wantOwner(t, "", "ann is banned")
		f.after(testGrace)
		f.wantOwner(t, "", "LiveKit is silent")
		f.lk.setListStatus(0)
		f.after(testGrace)
		f.wantOwner(t, "", "the ban gave den a new voice room, with nobody in it yet")
		f.room, _ = f.session(t, "ann2", f.ch)
		f.talking(map[string]int64{"ann2": 20})
		f.after(time.Second)
		f.wantOwner(t, "ann2", "LiveKit answers")
		f.wantChanges(t, "ann none none_eligible", "none ann2 filled")
	})
	// A room from before a restart: nobody has looked into it yet.
	t.Run("after a restart", func(t *testing.T) {
		f := newCloseFixture(t)
		ch, err := f.srv.store.CreateTemporaryRoom(context.Background(), f.ids["ann"], "ops2", true, schema.CreateTemporaryRoomRequestV1{Name: "den"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.srv.store.AddChannelMember(context.Background(), "system", ch.ID, f.ids["ann2"], 0); err != nil {
			t.Fatal(err)
		}
		o := &ownerFixture{closeFixture: f, ch: ch, room: f.holder(t, "ann", ch).RoomName}
		o.talking(map[string]int64{"ann2": 20})
		if got := f.p.roomPresence(ch.ID); got != nil {
			t.Errorf("before a pass %+v are in it", got)
		}
		f.after(testGrace)
		f.after(testGrace - time.Second)
		o.wantOwner(t, "ann", "a restart gives her a whole period")
		f.after(time.Second)
		o.wantOwner(t, "ann2", "after it")
	})
}

// TestTemporaryRoomOwnerReturnsAtTheCommit: a session asked for before the
// transfer commits keeps the room, and one asked for after does not give it
// back.
func TestTemporaryRoomOwnerReturnsAtTheCommit(t *testing.T) {
	due := func(t *testing.T) *ownerFixture {
		f := newOwnerFixture(t, "ann2")
		f.talking(map[string]int64{"ann2": 20})
		f.after(time.Second)
		f.after(testGrace - time.Second)
		return f
	}
	t.Run("before", func(t *testing.T) {
		f := due(t)
		asked := 0
		f.p.passOnSeam = func() { asked++; f.p.roomSession(f.ch.ID, f.ids["ann"]) }
		f.after(time.Second)
		if asked != 1 {
			t.Fatalf("the poller was asked %d times inside the transaction, want 1", asked)
		}
		f.p.passOnSeam = nil
		f.wantOwner(t, "ann", "she asked in time")
		f.talking(map[string]int64{"ann": 99, "ann2": 20})
		for range 3 {
			f.after(testGrace)
		}
		f.wantOwner(t, "ann", "and came")
		f.wantChanges(t)
	})
	t.Run("before, with the token she had", func(t *testing.T) {
		f := due(t)
		f.p.passOnSeam = func() {
			f.p.mu.Lock()
			defer f.p.mu.Unlock()
			for _, r := range f.p.rooms {
				if r.channelID == f.ch.ID {
					r.participants[f.ids["ann"]] = voiceSeen{}
				}
			}
		}
		f.after(time.Second)
		f.wantOwner(t, "ann", "a pass saw her back in time")
	})
	t.Run("after", func(t *testing.T) {
		f := due(t)
		f.after(time.Second)
		f.wantOwner(t, "ann2", "the period is over")
		if _, code := f.session(t, "ann", f.ch); code >= 300 {
			t.Fatalf("session = %d", code)
		}
		f.talking(map[string]int64{"ann": 99, "ann2": 20})
		for range 3 {
			f.after(testGrace)
		}
		f.wantOwner(t, "ann2", "with ann back")
		f.wantChanges(t, "ann ann2 owner_left")
	})
}

// TestTemporaryRoomOthersLeaveAtTheCommit: when the last other person goes
// between the poller's look and the commit, there is nobody to pass the room
// on to. It stays its owner's and closes as empty; an agent that is still
// there is nobody either.
func TestTemporaryRoomOthersLeaveAtTheCommit(t *testing.T) {
	for _, tt := range []struct {
		name  string
		agent bool
	}{
		{"nobody left", false},
		{"only an agent left", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := newAgentRoomFixture(t)
			f := ownerFixtureOf(t, a.closeFixture, "ann2")
			with := func(people map[string]int64) map[string]int64 {
				if tt.agent {
					people["robo"] = 1
				}
				return people
			}
			if tt.agent {
				a.mustJoin(t, f.ch)
				if room, code := f.session(t, "robo", f.ch); room != f.room {
					t.Fatalf("session of robo = %q, %d", room, code)
				}
			}
			f.talking(with(map[string]int64{"ann": 5, "ann2": 20}))
			f.after(time.Second)
			f.talking(with(map[string]int64{"ann2": 20}))
			f.after(time.Second)
			f.after(testGrace - time.Second)
			asked := 0
			f.p.passOnSeam = func() {
				asked++
				// As a moderator's removal from voice does it.
				f.p.mu.Lock()
				defer f.p.mu.Unlock()
				for _, r := range f.p.rooms {
					if r.channelID == f.ch.ID {
						delete(r.participants, f.ids["ann2"])
						if _, there := r.participants[f.ids["robo"]]; there != tt.agent {
							t.Errorf("robo is in the room: %t, want %t", there, tt.agent)
						}
					}
				}
			}
			f.after(time.Second)
			if asked != 1 {
				t.Fatalf("the poller was asked %d times inside the transaction, want 1", asked)
			}
			f.p.passOnSeam = nil
			f.wantOwner(t, "ann", "with nobody it could pass on to")
			f.talking(with(map[string]int64{}))
			f.after(time.Second)
			f.after(testGrace)
			f.wantClosed(t, f.ch, schema.TemporaryRoomCloseEmpty, f.room)
			f.wantChanges(t)
		})
	}
}

// TestTemporaryRoomOwnerIsTold: a change of owner reaches the people in the
// room as a channel and a member list, whether the poller made it or it came
// with another write.
func TestTemporaryRoomOwnerIsTold(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(t *testing.T, f *ownerFixture)
	}{
		{"by the poller", func(_ *testing.T, f *ownerFixture) {
			f.talking(map[string]int64{"ann2": 20, "cat": 30})
			f.after(time.Second)
			f.after(testGrace)
		}},
		{"by a ban", func(t *testing.T, f *ownerFixture) {
			if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/ops2/bans/%d", f.ids["ann"]), f.rootTok, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("ban = %d %s", rec.Code, rec.Body)
			}
		}},
		{"by the route", func(t *testing.T, f *ownerFixture) {
			if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/temporary-rooms/%d/owner", f.ch.ID), f.tokens["mo"], fmt.Sprintf(`{"principal_id":%d}`, f.ids["ann2"])); rec.Code != http.StatusNoContent {
				t.Fatalf("owner = %d %s", rec.Code, rec.Body)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newOwnerFixture(t, "ann2", "cat")
			f.talking(map[string]int64{"ann": 5, "ann2": 20, "cat": 30})
			f.after(time.Second)
			ts := httptest.NewServer(f.srv.Handler())
			t.Cleanup(ts.Close)
			c := dialEvents(t, strings.Replace(ts.URL, "http", "ws", 1), "/v1/events/ws?channel=den", f.tokens["cat"])
			// The socket is subscribed once it sent the roster.
			if first := c.next(); first.schema != schema.SessionRosterSchemaV1 {
				t.Fatalf("first frame = %v", first)
			}
			tt.do(t, f)
			f.wantOwner(t, "ann2", "after it")
			channel, roster := false, false
			for !channel || !roster {
				fr := c.next()
				if fr.schema == schema.ChannelSchemaV1 && fr.channel.RoomOwnerID == f.ids["ann2"] {
					channel = true
				}
				if fr.schema == schema.ChannelMembersSchemaV1 {
					roster = slices.ContainsFunc(fr.members.Members, func(m schema.ChannelMemberV1) bool {
						return m.PrincipalID == f.ids["ann2"] && m.Manages != nil && *m.Manages
					})
				}
			}
		})
	}
}

// TestPutTemporaryRoomOwnerRoute is the route's answers.
func TestPutTemporaryRoomOwnerRoute(t *testing.T) {
	for _, tt := range []struct {
		name   string
		as     string
		to     string
		body   string // instead of to
		setup  func(t *testing.T, f *ownerFixture)
		status int
		code   string
	}{
		{name: "the server's owner", as: "root", to: "ann2", status: 204},
		{name: "a manager of the lobby", as: "mo", to: "ann2", status: 204},
		{name: "who has it already", as: "mo", to: "ann", status: 204},
		{name: "a manager of the lobby, for an invite-only room they cannot see", as: "mo", to: "ann2", status: 204, setup: func(t *testing.T, f *ownerFixture) {
			if rec := f.do(t, http.MethodPut, putRoomPath(f.ch.ID), f.tokens["ann"], `{"access":"invite_only"}`); rec.Code != http.StatusOK {
				t.Fatalf("switch = %d %s", rec.Code, rec.Body)
			}
		}},
		{name: "the room's owner", as: "ann", to: "ann2", status: 403, code: "forbidden"},
		{name: "a person in it", as: "ann2", to: "ann2", status: 403, code: "forbidden"},
		{name: "an agent", as: "robo", to: "ann2", status: 403, code: "forbidden"},
		{name: "an agent as the owner", as: "root", to: "robo", status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
		{name: "someone who is not in it", as: "root", to: "bob", status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
		{name: "someone in it, not in its voice", as: "root", to: "cat", status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
		{name: "an id nobody has", as: "root", body: `{"principal_id":99999}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
		{name: "no person", as: "root", body: `{}`, status: 400, code: "invalid_request"},
		{name: "another field", as: "root", body: `{"principal_id":1,"force":true}`, status: 400, code: "invalid_request"},
		{name: "a closed room", as: "root", to: "ann2", status: 409, code: "channel_archived", setup: func(t *testing.T, f *ownerFixture) {
			if rec := f.do(t, http.MethodDelete, putRoomPath(f.ch.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("end = %d %s", rec.Code, rec.Body)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newOwnerFixture(t, "ann2", "cat")
			f.talking(map[string]int64{"ann": 5, "ann2": 20, "robo": 21})
			f.after(time.Second)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			before, was := len(f.changes(t)), f.owner(t)
			body := tt.body
			if body == "" {
				body = fmt.Sprintf(`{"principal_id":%d}`, f.ids[tt.to])
			}
			rec := f.do(t, http.MethodPut, putRoomPath(f.ch.ID)+"/owner", f.tokens[tt.as], body)
			if tt.code != "" {
				assertErrorBody(t, rec, tt.status, tt.code)
				if f.owner(t) != was || len(f.changes(t)) != before {
					t.Errorf("a refused change made %q the owner, trail %q", f.owner(t), f.changes(t))
				}
				return
			}
			if rec.Code != tt.status {
				t.Fatalf("answer = %d %s, want %d", rec.Code, rec.Body, tt.status)
			}
			f.wantOwner(t, tt.to, "after it")
			if tt.to != was {
				f.wantChanges(t, was+" "+tt.to+" reassigned")
			}
		})
	}
	// What a refusal says does not tell why the person may not.
	t.Run("one answer for everyone who may not", func(t *testing.T) {
		f := newOwnerFixture(t, "ann2")
		f.talking(map[string]int64{"ann": 5, "robo": 21})
		f.after(time.Second)
		answers := map[string]bool{}
		for _, id := range []int64{f.ids["bob"], f.ids["dora"], f.ids["robo"], 99999} {
			answers[f.do(t, http.MethodPut, putRoomPath(f.ch.ID)+"/owner", f.tokens["mo"], fmt.Sprintf(`{"principal_id":%d}`, id)).Body.String()] = true
		}
		if len(answers) != 1 {
			t.Errorf("answers = %v, want one", answers)
		}
	})
}

// TestOwnerlessRoomRoutes: over REST a manager of the lobby manages an
// invite-only room that has no owner without being in it, and still cannot
// read it, add anybody to it or open it (03 §6.7).
func TestOwnerlessRoomRoutes(t *testing.T) {
	f := newOwnerFixture(t, "ann2", "cat")
	if rec := f.do(t, http.MethodPut, putRoomPath(f.ch.ID), f.tokens["ann"], `{"access":"invite_only"}`); rec.Code != http.StatusOK {
		t.Fatalf("switch = %d %s", rec.Code, rec.Body)
	}
	type call struct {
		name, method, path, body string
		owned, ownerless         int // the status with an owner, and without
	}
	den, id := "/v1/channels/den", putRoomPath(f.ch.ID)
	who := func(name string) string { return fmt.Sprint(f.ids[name]) }
	calls := []call{
		// Never.
		{"reads its messages", "GET", "/v2/channels/den/messages", "", 404, 404},
		{"reads its members", "GET", den + "/members", "", 404, 404},
		{"sees who is in its voice", "GET", den + "/voice", "", 404, 404},
		{"posts in it", "POST", "/v2/channels/den/messages", `{"body":"hi"}`, 404, 404},
		{"asks for its voice", "POST", den + "/voice/session", "", 404, 404},
		{"joins it", "POST", id + "/join", "", 404, 404},
		{"adds themselves", "PUT", den + "/members/" + who("mo"), "", 404, 404},
		{"adds another", "PUT", den + "/members/" + who("bob"), "", 404, 404},
		{"adds another by id", "POST", den + "/members", `{"id":` + who("bob") + `}`, 404, 404},
		{"opens it", "PUT", id, `{"access":"member_visible"}`, 404, 403},
		// While it has no owner.
		{"lists its bans", "GET", den + "/bans", "", 404, 200},
		{"renames it", "PUT", id, `{"name":"den"}`, 404, 200},
		{"sets its capacity", "PUT", id, `{"capacity":5}`, 404, 200},
		{"removes someone", "DELETE", den + "/members/" + who("cat"), "", 404, 204},
		{"bans someone", "PUT", den + "/bans/" + who("ann2"), "", 404, 204},
		{"lifts the ban", "DELETE", den + "/bans/" + who("ann2"), "", 404, 204},
	}
	run := func(ownerless bool, as string) {
		t.Helper()
		for _, c := range calls {
			want := c.owned
			if ownerless {
				want = c.ownerless
			}
			if rec := f.do(t, c.method, c.path, f.tokens[as], c.body); rec.Code != want {
				t.Errorf("%s, no owner %t: %s %s = %d %s, want %d", as, ownerless, c.name, c.path, rec.Code, rec.Body, want)
			}
		}
	}
	run(false, "mo")
	if _, err := f.srv.store.SetVoiceAllowed(context.Background(), "system", 0, f.ids["ann"], false); err != nil {
		t.Fatal(err)
	}
	f.wantOwner(t, "", "ann may not use voice")
	run(true, "mo")
	// A person of the lobby who does not manage it gets nothing.
	for i := range calls {
		calls[i].ownerless = 404
	}
	run(true, "bob")
	if f.inRoomNow(t, "mo") {
		t.Error("the manager of the lobby is in the room")
	}
	// Closed, it is nobody's to manage.
	if rec := f.do(t, http.MethodDelete, id, f.tokens["mo"], ""); rec.Code != http.StatusNoContent {
		t.Fatalf("end = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, "GET", den+"/bans", f.tokens["mo"], ""); rec.Code == http.StatusOK {
		t.Errorf("the bans of the closed room = %d %s", rec.Code, rec.Body)
	}
}

func (f *ownerFixture) inRoomNow(t *testing.T, who string) bool {
	t.Helper()
	members, err := f.srv.store.ListChannelMembers(context.Background(), f.ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(members, func(m store.ChannelMember) bool { return m.PrincipalID == f.ids[who] })
}

// TestTemporaryRoomFlow is a room's life over the API alone: the settings, the
// lobby and the cell, then start, join, add, switch, ban, pass on and end.
func TestTemporaryRoomFlow(t *testing.T) {
	f := &closeFixture{presenceFixture: newPresenceFixture(t, presenceOpts{auth: AuthRequired})}
	f.srv.makesRooms = true
	f.p = f.srv.voice
	f.clock.Set(time.Now().Add(time.Second))
	want := func(status int, method, path, as, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := f.do(t, method, path, f.tokens[as], body)
		if rec.Code != status {
			t.Fatalf("%s: %s %s = %d %s, want %d", as, method, path, rec.Code, rec.Body, status)
		}
		return rec
	}
	id := func(who string) string { return fmt.Sprint(f.ids[who]) }
	for _, who := range []string{"ann2", "bob"} {
		want(204, "PUT", "/v1/channels/ops2/members/"+id(who), "root", "")
	}
	// Off by default, three times over.
	assertErrorBody(t, want(409, "POST", createRoomPath("ops2"), "ann", `{}`), 409, schema.ErrorCodeTemporaryRoomsOff)
	want(200, "PUT", "/v1/temporary-rooms/settings", "root", `{"enabled":true}`)
	assertErrorBody(t, f.do(t, "POST", createRoomPath("ops2"), f.tokens["ann"], `{}`), 404, "channel_not_found")
	want(200, "PUT", fmt.Sprintf("/v1/channels/%d/settings", f.ops2.ID), "root", `{"visibility":"public","temporary_room_lobby":true}`)
	assertErrorBody(t, f.do(t, "POST", createRoomPath("ops2"), f.tokens["ann"], `{}`), 403, schema.ErrorCodePermissionDenied)
	doc := decodeBody[schema.PermissionsResponseV1](t, want(200, "GET", "/v1/permissions", "root", ""))
	change, err := json.Marshal(schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: []schema.PermissionChangeV1{{Permission: schema.PermCreateTemporaryRooms, Role: schema.PermissionRoleMember, Granted: true}}})
	if err != nil {
		t.Fatal(err)
	}
	want(200, "PUT", "/v1/permissions", "root", string(change))

	room := decodeBody[schema.CreateChannelResponseV1](t, want(201, "POST", createRoomPath("ops2"), "ann", `{"name":"den"}`)).Channel
	if !room.Temporary || room.RoomOwnerID != f.ids["ann"] {
		t.Fatalf("room = %+v", room)
	}
	path := putRoomPath(room.ID)
	want(201, "POST", path+"/join", "ann2", "")
	want(200, "PUT", path, "ann", `{"access":"invite_only"}`)
	want(404, "POST", path+"/join", "bob", "")
	want(204, "PUT", "/v1/channels/den/members/"+id("bob"), "ann", "")
	want(200, "PUT", path, "ann", `{"access":"member_visible"}`)
	want(204, "PUT", "/v1/channels/den/bans/"+id("bob"), "ann", "")
	want(403, "POST", path+"/join", "bob", "")

	ch, err := f.srv.store.ChannelByID(context.Background(), room.ID)
	if err != nil {
		t.Fatal(err)
	}
	voice, _ := f.session(t, "ann", ch)
	f.lk.setRoom(voice, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000}, fakeParticipant{identity: f.identity("ann2"), joinedMs: 2_000})
	f.after(time.Second)
	f.lk.setRoom(voice, fakeParticipant{identity: f.identity("ann2"), joinedMs: 2_000})
	f.after(time.Second)
	f.after(testGrace)
	want(403, "PUT", path, "ann", `{"capacity":4}`)
	if got := decodeBody[schema.ChannelSettingsResponseV1](t, want(200, "PUT", path, "ann2", `{"capacity":4}`)).Channel; got.RoomOwnerID != f.ids["ann2"] || got.Capacity != 4 {
		t.Errorf("room after ann left = %+v", got)
	}
	want(403, "DELETE", path, "ann", "")
	want(204, "DELETE", path, "ann2", "")
	want(404, "GET", "/v2/channels/den/messages", "ann2", "")
	want(200, "GET", path+"/messages", "root", "")
}

// TestTemporaryRoomTransferFullChain is the rule 3 chain across a change of
// owner (issue #3237): ann leaves her room, and after the grace period it is
// ann2's. ann, an ordinary participant now, raises an ordinary approval in the
// lobby, which is notified. ann2, who owns a room started from that lobby and
// is a member there without can_decide, is refused the decision; root, who
// holds can_decide, resolves it, and the trail has all of it in order. Owning a
// room is never a standing to approve.
func TestTemporaryRoomTransferFullChain(t *testing.T) {
	ctx := context.Background()
	var notified atomic.Int64
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		notified.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(ntfy.Close)
	c := &closeFixture{presenceFixture: newPresenceFixture(t, presenceOpts{auth: AuthRequired,
		ntfy: approvals.NtfyConfig{Server: ntfy.URL, ApprovalsTopic: "approvals", UrgentTopic: "urgent", Timeout: time.Second}})}
	t.Cleanup(c.srv.approvals.Close)
	c.srv.makesRooms = true
	c.p = c.srv.voice
	c.clock.Set(time.Now().Add(time.Second))
	openForRooms(t, c.authFixture, c.ops2)
	// cat is in the room and asks for the approval.
	f := ownerFixtureOf(t, c, "cat")
	yes := true
	if _, err := f.srv.store.PutChannelMember(ctx, "system", f.ops2.ID, f.root.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, http.MethodPost, putRoomPath(f.ch.ID)+"/join", f.tokens["ann2"], ""); rec.Code != http.StatusCreated {
		t.Fatalf("join = %d %s", rec.Code, rec.Body)
	}
	waitNtfy := func(want int64, what string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); notified.Load() < want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s was never notified (got %d, want %d)", what, notified.Load(), want)
			}
		}
	}

	// Request and notify. The room itself takes no request, as before.
	body := func(channelID int64) string {
		return string(mustJSONString(schema.CreateApprovalRequestV1{RequesterID: f.ids["cat"], ChannelID: channelID, Title: "Ship it", Body: "now",
			Options: []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}}, Deadline: schema.NewTimestamp(time.Now().Add(time.Hour)), Quorum: 1}))
	}
	assertErrorBody(t, f.do(t, "POST", "/v1/approvals", f.tokens["cat"], body(f.ch.ID)), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
	rec := f.do(t, "POST", "/v1/approvals", f.tokens["cat"], body(f.ops2.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("raise = %d %s", rec.Code, rec.Body)
	}
	id := decodeBody[schema.CreateApprovalResponseV1](t, rec).Approval.ID
	waitNtfy(1, "the approval request")

	// While the approval waits, the owner leaves, and the room passes on.
	f.talking(map[string]int64{"ann": 5, "ann2": 20})
	f.after(time.Second)
	f.talking(map[string]int64{"ann2": 20})
	f.after(time.Second)
	f.after(testGrace)
	f.wantOwner(t, "ann2", "after the grace period")
	for who, want := range map[string]bool{"ann": false, "ann2": true} {
		if manages, err := f.srv.store.ManagesChannel(ctx, f.ch.ID, f.ids[who]); err != nil || manages != want {
			t.Fatalf("%s manages the room = %t, %v; want %t", who, manages, err, want)
		}
	}

	// Neither the old nor the new owner decides it; whoever holds can_decide
	// does.
	decide := func(who string) *httptest.ResponseRecorder {
		return f.do(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", id), f.tokens[who], `{"option_id":"yes","reason":"mine"}`)
	}
	for _, who := range []string{"ann", "ann2"} {
		assertErrorBody(t, decide(who), http.StatusForbidden, schema.ErrorCodeDecisionNotPermitted)
	}
	if a, err := f.srv.store.ApprovalByID(ctx, id); err != nil || a.State != schema.ApprovalStatePending {
		t.Fatalf("after the refusals, approval = %+v, %v; want pending", a, err)
	}
	if rec := decide("root"); rec.Code != http.StatusOK {
		t.Fatalf("root decides = %d %s", rec.Code, rec.Body)
	}
	waitNtfy(2, "the resolution")

	// Audit, in order.
	watched := map[string]bool{schema.AuditActionTemporaryRoomCreated: true, schema.AuditActionTemporaryRoomOwnerChanged: true,
		store.AuditApprovalCreated: true, "notify_sent": true, store.AuditDecisionCast: true, store.AuditApprovalResolved: true}
	ann, ann2 := principalActorOf(f.ids["ann"]), principalActorOf(f.ids["ann2"])
	a := fmt.Sprintf(" approval:%d ", id)
	want := []string{
		schema.AuditActionTemporaryRoomCreated + fmt.Sprintf(" channel:%d ", f.ch.ID) + ann,
		store.AuditApprovalCreated + a + principalActorOf(f.ids["cat"]),
		"notify_sent" + a + "system",
		schema.AuditActionTemporaryRoomOwnerChanged + fmt.Sprintf(" channel:%d system from=%s to=%s reason=owner_left", f.ch.ID, ann, ann2),
		store.AuditDecisionCast + a + principalActorOf(f.root.ID),
		store.AuditApprovalResolved + a + "system",
		"notify_sent" + a + "system",
	}
	var chain []string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		chain = nil
		for _, e := range f.audit(t) {
			if !watched[e.Action] {
				continue
			}
			line := e.Action + " " + e.Subject + " " + e.Actor
			if e.Action == schema.AuditActionTemporaryRoomOwnerChanged {
				line += " " + e.Detail
			}
			chain = append(chain, line)
		}
		// The last row is written after ntfy answered.
		if len(chain) >= len(want) || time.Now().After(deadline) {
			break
		}
	}
	if !slices.Equal(chain, want) {
		t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
	}
}
