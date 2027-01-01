package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// expectBlocks reads one frame and expects conch.blocks_changed.v1, which
// carries its schema name and nothing else.
func (c *personClient) expectBlocks() {
	c.t.Helper()
	if raw := c.raw(); string(raw) != `{"schema":"conch.blocks_changed.v1"}` {
		c.t.Fatalf("next frame = %s, want %s", raw, schema.BlocksChangedSchemaV1)
	}
}

// The person stream carries conch.blocks_changed.v1 to every device of the
// person whose list changed, and to nobody else (issue #3710). Each step ends
// with a marker frame to every socket, so "nothing" is seen as the marker
// being next.
func TestPersonStreamBlocksChanged(t *testing.T) {
	f := newPersonFixture(t)
	f.srv.relaxNotificationLimits()
	f.srv.dmFrameAccess = allowPersonDMFixture
	base := wsTestServer(t, f.srv)
	sockets := []struct {
		name  string
		who   int64
		owner bool
		c     *personClient
	}{
		{name: "blocker, first device", who: f.alice.ID, owner: true, c: dialPerson(t, base, f.aliceTok)},
		{name: "blocker, second device", who: f.alice.ID, owner: true, c: dialPerson(t, base, f.aliceTok2)},
		{name: "the blocked person", who: f.bob.ID, c: dialPerson(t, base, f.bobTok)},
		{name: "a third person", who: f.carol.ID, c: dialPerson(t, base, f.carolTok)},
	}
	for _, s := range sockets {
		s.c.open()
	}

	// Who is flagged, seen on the hub itself: an agent and a guest cannot
	// open a socket, but must not be owed one either.
	guest := newGuest(t, f.srv, "", time.Hour, time.Hour, f.general.ID)
	idle := map[string]*personSub{}
	for name, id := range map[string]int64{"blocker": f.alice.ID, "blocked": f.bob.ID, "third": f.carol.ID, "guest": guest.Principal.ID, "agent": f.bot.ID} {
		idle[name] = f.srv.person.subscribe(id, 0, name)
		t.Cleanup(idle[name].cancel)
	}

	// A guest and an agent hold no person stream and no block list, so they
	// are refused both; being blocked, they are told nothing.
	for name, token := range map[string]string{"guest": guest.Token, "agent": f.botTok} {
		if c, status, _ := tryDialPerson(t, base, personPath, token); c != nil || status != http.StatusForbidden {
			t.Errorf("%s opened the person stream: %d", name, status)
		}
		if rec := f.do(t, "PUT", blockPath(f.alice.ID), token, ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s block = %d %s, want 403", name, rec.Code, rec.Body)
		}
	}

	steps := []struct {
		name, method string
		target       int64
		status       int
		frame        bool
	}{
		{"block", "PUT", f.bob.ID, 200, true},
		{"repeat block", "PUT", f.bob.ID, 200, false},
		{"unblock", "DELETE", f.bob.ID, 204, true},
		{"repeat unblock", "DELETE", f.bob.ID, 204, false},
		{"block of an agent", "PUT", f.bot.ID, 200, true},
		{"a refused block", "PUT", 987654, 404, false},
	}
	for i, st := range steps {
		if rec := f.do(t, st.method, blockPath(st.target), f.aliceTok, ""); rec.Code != st.status {
			t.Fatalf("%s = %d %s, want %d", st.name, rec.Code, rec.Body, st.status)
		}
		for name, sub := range idle {
			want := st.frame && name == "blocker"
			if got := sub.takeBlocks(); got != want {
				t.Errorf("%s: %s owed = %v, want %v", st.name, name, got, want)
			}
			if woken := len(sub.wake) > 0; woken != want {
				t.Errorf("%s: %s woken = %v, want %v", st.name, name, woken, want)
			}
			select {
			case <-sub.wake:
			default:
			}
		}
		// The signal is read before the marker is sent: the two have no
		// order of their own.
		for _, s := range sockets {
			if st.frame && s.owner {
				s.c.expectBlocks()
			}
		}
		marker := int64(i + 1)
		for _, id := range []int64{f.alice.ID, f.bob.ID, f.carol.ID} {
			if err := f.srv.person.publish(id, changedDoc(id, marker)); err != nil {
				t.Fatal(err)
			}
		}
		for _, sub := range idle {
			sub.take() // the marker, so that the next step sees only its own wake
			select {
			case <-sub.wake:
			default:
			}
		}
		for _, s := range sockets {
			t.Run(st.name+"/"+s.name, func(t *testing.T) {
				c := &personClient{t: t, conn: s.c.conn}
				c.expectChanged(marker)
			})
		}
	}
}

// Changes that commit while a stream is opening, after it subscribed, are not
// lost: the stream sends one frame for all of them after its snapshots. The
// list read once the stream is open has every change made before.
func TestPersonStreamBlocksChangedWhileOpening(t *testing.T) {
	tests := []struct {
		name    string
		changes []string // the writes made while the snapshot is built
	}{
		{"one block", []string{"PUT"}},
		{"a burst is one frame", []string{"PUT", "DELETE", "PUT", "DELETE", "PUT"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPersonFixture(t)
			f.srv.relaxNotificationLimits()
			f.srv.dmFrameAccess = allowPersonDMFixture
			// Made with no socket open: nothing replays it.
			if rec := f.do(t, "PUT", blockPath(f.carol.ID), f.aliceTok, ""); rec.Code != 200 {
				t.Fatal(rec.Code, rec.Body)
			}
			f.srv.dmSnapshotSource = func(ctx context.Context, id int64) (personDMSnapshot, error) {
				for _, method := range tt.changes {
					if rec := f.do(t, method, blockPath(f.bob.ID), f.aliceTok, ""); rec.Code >= 300 {
						t.Errorf("%s = %d %s", method, rec.Code, rec.Body)
					}
				}
				doc, err := f.srv.emptyDMSnapshot(ctx, id)
				return personDMSnapshot{doc: doc}, err
			}
			alice := dialPerson(t, wsTestServer(t, f.srv), f.aliceTok)
			alice.open()
			alice.expectBlocks()
			if err := f.srv.person.publish(f.alice.ID, changedDoc(f.alice.ID, 1)); err != nil {
				t.Fatal(err)
			}
			alice.expectChanged(1)
		})
	}
}
