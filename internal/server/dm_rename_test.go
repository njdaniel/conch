package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// A rename reaches exactly the people whose own list of conversations shows
// the new name (issue #3816). Who is owed a frame is read from the hub, so an
// absence needs no wait.
func TestDMRenameAudience(t *testing.T) {
	f := newDMFixture(t)
	ctx := t.Context()
	subject := f.join(t)
	general, err := f.srv.store.ChannelByName(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	state := func(t *testing.T, who dmMember, conv int64, to string) {
		t.Helper()
		if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/dms/%d/state", conv), who.tok, fmt.Sprintf(`{"state":%q}`, to)); rec.Code != http.StatusOK {
			t.Fatalf("state %s: %d %s", to, rec.Code, rec.Body)
		}
	}
	block := func(t *testing.T, who dmMember, id int64) {
		t.Helper()
		if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/blocks/%d", id), who.tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("block: %d %s", rec.Code, rec.Body)
		}
	}
	leave := func(t *testing.T, who dmMember) {
		t.Helper()
		if _, err := f.srv.store.RemoveChannelMember(ctx, "system", general.ID, who.p.ID); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name string
		// opens is who opened the conversation: the reader, the subject, or
		// "" for none at all.
		opens   string
		message bool
		then    func(t *testing.T, reader dmMember, conv int64)
		// told is whether the reader is sent the signal. shown is whether the
		// reader's snapshot names the subject, where that is not the same.
		told  bool
		shown bool
	}{
		{name: "has messages", opens: "reader", message: true, told: true, shown: true},
		{name: "opened it and nobody wrote", opens: "reader", told: true, shown: true},
		{name: "does not know the subject opened it", opens: "subject"},
		{name: "has no conversation"},
		{
			name: "archived it", opens: "reader", message: true, told: true, shown: true,
			then: func(t *testing.T, r dmMember, conv int64) { state(t, r, conv, "archived") },
		},
		{
			name: "hid it", opens: "reader", message: true,
			then: func(t *testing.T, r dmMember, conv int64) { state(t, r, conv, "hidden") },
		},
		{
			name: "blocks the subject", opens: "reader", message: true, told: true, shown: true,
			then: func(t *testing.T, r dmMember, _ int64) { block(t, r, subject.p.ID) },
		},
		{
			name: "is blocked by the subject", opens: "reader", message: true, told: true, shown: true,
			then: func(t *testing.T, r dmMember, _ int64) { block(t, subject, r.p.ID) },
		},
		{
			// Not contactable any more, but what was said keeps its name.
			name: "shares no channel any more", opens: "reader", message: true, told: true, shown: true,
			then: func(t *testing.T, r dmMember, _ int64) { leave(t, r) },
		},
		{
			name: "shares no channel any more, and nobody wrote", opens: "reader",
			then: func(t *testing.T, r dmMember, _ int64) { leave(t, r) },
		},
		{
			// No DM frame is delivered then; the next read shows the name.
			name: "has direct messages off", opens: "reader", message: true, shown: true,
			then: func(t *testing.T, r dmMember, _ int64) {
				if _, err := f.srv.store.SetDMAllowed(ctx, "system", f.root.ID, r.p.ID, false, f.srv.now()); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	type listener struct {
		who  dmMember
		conv int64
		sub  *personSub
	}
	readers := make([]listener, len(cases))
	for i, tc := range cases {
		r := listener{who: f.join(t)}
		switch tc.opens {
		case "reader":
			r.conv = f.mustOpen(t, r.who, subject.p.ID).ID
		case "subject":
			r.conv = f.mustOpen(t, subject, r.who.p.ID).ID
		}
		if tc.message {
			f.send(t, r.conv, r.who.p.ID, f.srv.now())
		}
		readers[i] = r
	}
	disabled := f.join(t)
	f.send(t, f.mustOpen(t, disabled, subject.p.ID).ID, disabled.p.ID, f.srv.now())
	guest := newGuest(t, f.srv, "Pat", time.Hour, 2*time.Hour)
	for i, tc := range cases {
		if tc.then != nil {
			tc.then(t, readers[i].who, readers[i].conv)
		}
	}
	if _, err := f.srv.store.DisablePrincipal(ctx, "system", disabled.p.ID); err != nil {
		t.Fatal(err)
	}
	doc, err := f.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Members see only the people they share a channel with.
	if _, err := f.srv.store.PutPermissions(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, schema.PutPermissionsRequestV1{
		Revision: doc.Revision,
		Changes:  []schema.PermissionChangeV1{{Permission: schema.PermSeeMemberDirectory, Role: schema.PermissionRoleMember}},
	}, f.srv.now()); err != nil {
		t.Fatal(err)
	}

	listen := func(id int64) *personSub { return f.srv.person.subscribe(id, 0, "test") }
	for i := range readers {
		readers[i].sub = listen(readers[i].who.p.ID)
	}
	nobody := map[string]*personSub{"the subject": listen(subject.p.ID), "a disabled peer": listen(disabled.p.ID), "a guest": listen(guest.Principal.ID)}
	rename := func(name string, want int) {
		t.Helper()
		if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/name", subject.p.ID), subject.tok, fmt.Sprintf(`{"name":%q}`, name)); rec.Code != want {
			t.Fatalf("rename to %q: %d %s, want %d", name, rec.Code, rec.Body, want)
		}
		f.srv.dmRenames.wg.Wait() // everybody owed the signal has it
	}
	rename("newname", http.StatusOK)
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := readers[i]
			frames, live := r.sub.take()
			if !live {
				t.Fatal("the stream was dropped")
			}
			var got []schema.DMChangedV1
			for _, frame := range frames {
				var change schema.DMChangedV1
				if err := json.Unmarshal(frame.raw, &change); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(frame.raw), "newname") {
					t.Errorf("the signal carries the name: %s", frame.raw)
				}
				got = append(got, change)
			}
			var want []schema.DMChangedV1
			if tc.told {
				want = []schema.DMChangedV1{{Schema: schema.DMChangedSchemaV1, ConversationID: r.conv, Kind: schema.DMChangeParticipant}}
			}
			if !slices.Equal(got, want) {
				t.Errorf("sent %+v, want %+v", got, want)
			}
			snap, err := f.srv.dmSnapshot(ctx, r.who.p.ID)
			if err != nil {
				t.Fatal(err)
			}
			shown := slices.ContainsFunc(snap.doc.Conversations, func(c schema.DMConversationV1) bool { return c.PeerName == "newname" })
			if shown != tc.shown {
				t.Errorf("the reader's own snapshot shows the name = %t, want %t", shown, tc.shown)
			}
		})
	}
	for who, sub := range nobody {
		if frames, _ := sub.take(); len(frames) != 0 {
			t.Errorf("%s was sent %s", who, frames[0].raw)
		}
	}

	// A name that did not change, or was refused, tells nobody.
	rename("newname", http.StatusOK)
	rename(readers[0].who.p.Name, http.StatusConflict)
	for i, tc := range cases {
		if frames, _ := readers[i].sub.take(); len(frames) != 0 {
			t.Errorf("no change, but the one who %s was sent %s", tc.name, frames[0].raw)
		}
	}

	// Only those with a socket cost a read.
	connected := map[int64]bool{readers[0].who.p.ID: true}
	asked := map[int64]bool{}
	told, err := f.srv.store.DMNameReaders(ctx, subject.p.ID, func(id int64) bool {
		asked[id] = true
		return connected[id]
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []store.DMNameReader{{Reader: readers[0].who.p.ID, ConversationID: readers[0].conv}}; !slices.Equal(told, want) {
		t.Errorf("with one peer connected: %+v, want %+v (asked %v)", told, want, slices.Sorted(maps.Keys(asked)))
	}
}

// On real sockets: both pages of the peer are told, and read the new name.
func TestDMRenameOnTheSocket(t *testing.T) {
	f := newDMFixture(t)
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	f.send(t, conv.ID, a.p.ID, f.srv.now())
	base := wsTestServer(t, f.srv)
	pages := []*personClient{dialPerson(t, base, b.tok), dialPerson(t, base, b.tok)}
	for _, page := range pages {
		page.open()
	}
	if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/name", a.p.ID), f.rootTok, `{"name":"by an operator"}`); rec.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	for _, page := range pages {
		var change schema.DMChangedV1
		page.expectFrame(schema.DMChangedSchemaV1, &change)
		if change.ConversationID != conv.ID || change.Kind != schema.DMChangeParticipant {
			t.Errorf("signal = %+v", change)
		}
	}
	var snap schema.DMSnapshotV1
	mustDMReply(t, f, b, http.MethodGet, "/v1/dms/snapshot", "", http.StatusOK, &snap)
	if len(snap.Conversations) != 1 || snap.Conversations[0].PeerName != "by an operator" {
		t.Errorf("the peer reads %+v", snap.Conversations)
	}
}

// The answer to a rename doesn't wait until the peers were looked up, so its
// time can't say who is connected. Renames made meanwhile are told of once.
func TestDMRenameAnswersBeforeTheLookup(t *testing.T) {
	f := newDMFixture(t)
	a, b := f.join(t), f.join(t)
	conv := f.mustOpen(t, a, b.p.ID)
	f.send(t, conv.ID, a.p.ID, f.srv.now())
	sub := f.srv.person.subscribe(b.p.ID, 0, "test")

	hold, started := make(chan struct{}), make(chan struct{}, 10)
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release) // before the server's own stop, which waits
	var lookups atomic.Int64
	tell := f.srv.dmRenames.tell
	f.srv.dmRenames.tell = func(ctx context.Context, subject int64) {
		lookups.Add(1)
		started <- struct{}{}
		<-hold
		tell(ctx, subject)
	}
	rename := func(name string) {
		t.Helper()
		answer := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answer <- f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/name", a.p.ID), f.rootTok, fmt.Sprintf(`{"name":%q}`, name))
		}()
		select {
		case rec := <-answer:
			if rec.Code != http.StatusOK {
				t.Fatalf("rename to %q: %d %s", name, rec.Code, rec.Body)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("the rename to %q waits for the lookup", name)
		}
	}
	rename("held 0")
	<-started
	for i := 1; i <= 8; i++ {
		rename(fmt.Sprintf("held %d", i))
	}
	if frames, _ := sub.take(); len(frames) != 0 {
		t.Errorf("sent before the lookup: %s", frames[0].raw)
	}
	release()
	f.srv.dmRenames.wg.Wait()
	if n := lookups.Load(); n != 2 {
		t.Errorf("9 renames made %d lookups, want 2: the one held, and one for the rest", n)
	}
	// Both found the socket, which had not written the first signal yet.
	frames, live := sub.take()
	if !live || len(frames) != 1 {
		t.Errorf("the peer's socket: live %t with %d signals waiting, want 1", live, len(frames))
	}

	// One that was written is no reason to leave out the next.
	rename("held 9")
	f.srv.dmRenames.wg.Wait()
	if frames, _ := sub.take(); len(frames) != 1 {
		t.Errorf("a later rename left %d signals, want 1", len(frames))
	}
}

// A stop ends the lookup in flight, waits for it and starts no other.
func TestDMRenamesStop(t *testing.T) {
	started := make(chan struct{})
	var ended atomic.Bool
	told := make(chan int64, 3)
	d := newDMRenames(func(ctx context.Context, subject int64) {
		told <- subject
		close(started)
		<-ctx.Done()
		ended.Store(true)
	})
	d.add(1)
	<-started
	d.add(2)
	d.stop()
	if !ended.Load() {
		t.Error("stop returned before the lookup was over")
	}
	d.add(3)
	d.wg.Wait()
	d.stop()
	if got := <-told; got != 1 || len(told) != 0 {
		t.Errorf("told of %d and %d more, want only 1", got, len(told))
	}
}

// The lookup leaves the answer time to go out first, and renames made within
// that pause are one lookup for each person.
func TestDMRenamesPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		told := make(chan int64, 10)
		d := newDMRenames(func(_ context.Context, subject int64) { told <- subject })
		defer d.stop()
		for range 3 {
			d.add(1)
			d.add(2)
		}
		time.Sleep(dmRenameDelay - time.Nanosecond)
		synctest.Wait()
		if n := len(told); n != 0 {
			t.Errorf("%d lookups within the pause", n)
		}
		d.wg.Wait()
		close(told)
		got := slices.Sorted(func(yield func(int64) bool) {
			for subject := range told {
				if !yield(subject) {
					return
				}
			}
		})
		if want := []int64{1, 2}; !slices.Equal(got, want) {
			t.Errorf("told of %v, want %v", got, want)
		}
	})
}
