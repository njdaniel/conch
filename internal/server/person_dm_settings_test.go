package server

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// expectDMSettings reads one frame and expects conch.dm_settings_changed.v1,
// which carries its schema name and nothing else.
func (c *personClient) expectDMSettings() {
	c.t.Helper()
	if raw := c.raw(); string(raw) != `{"schema":"conch.dm_settings_changed.v1"}` {
		c.t.Fatalf("next frame = %s, want %s", raw, schema.DMSettingsChangedSchemaV1)
	}
}

// drained reports whether the subscription was woken, and clears it.
func (sub *personSub) drained() bool {
	select {
	case <-sub.wake:
		return true
	default:
		return false
	}
}

func dmPermissionPath(id int64) string {
	return fmt.Sprintf("/v1/principals/%d/dm-permission", id)
}

// The person stream carries conch.dm_settings_changed.v1 to every device of
// the person whose direct messages were turned off or on and to nobody else,
// not even to somebody they have a conversation with; the server-wide switch
// reaches everybody (issue #3782). Each step ends with a marker frame to every
// socket, so "nothing" is seen as the marker being next.
func TestPersonStreamDMSettingsChanged(t *testing.T) {
	f := newPersonFixture(t)
	f.srv.relaxNotificationLimits()
	// Alice and Bob have a conversation: of all people, Bob must not hear it.
	if rec := f.do(t, "POST", "/v1/dms", f.aliceTok, fmt.Sprintf(`{"peer_id":%d}`, f.bob.ID)); rec.Code >= 300 {
		t.Fatalf("open a conversation = %d %s", rec.Code, rec.Body)
	}
	base := wsTestServer(t, f.srv)
	sockets := []struct {
		name string
		who  int64
		c    *personClient
	}{
		{"alice, first device", f.alice.ID, dialPerson(t, base, f.aliceTok)},
		{"alice, second device", f.alice.ID, dialPerson(t, base, f.aliceTok2)},
		{"bob, whom alice writes with", f.bob.ID, dialPerson(t, base, f.bobTok)},
		{"carol", f.carol.ID, dialPerson(t, base, f.carolTok)},
	}
	for _, s := range sockets {
		s.c.open()
	}
	// Who is owed it, seen on the hub itself, with a socket that no server
	// loop empties.
	idle := map[int64]*personSub{}
	for _, p := range []store.Principal{f.alice, f.bob, f.carol} {
		idle[p.ID] = f.srv.person.subscribe(p.ID, 0, p.Name)
		t.Cleanup(idle[p.ID].cancel)
	}

	const (
		nobody   = int64(0)
		everyone = int64(-1)
		server   = "/v1/dms/settings"
	)
	steps := []struct {
		name, path, token, body string
		status                  int
		hears                   int64
	}{
		{"alice off", dmPermissionPath(f.alice.ID), f.rootTok, `{"dm_allowed":false}`, 200, f.alice.ID},
		{"alice off again", dmPermissionPath(f.alice.ID), f.rootTok, `{"dm_allowed":false}`, 200, nobody},
		{"alice on", dmPermissionPath(f.alice.ID), f.rootTok, `{"dm_allowed":true}`, 200, f.alice.ID},
		{"alice on again", dmPermissionPath(f.alice.ID), f.rootTok, `{"dm_allowed":true}`, 200, nobody},
		{"bob off", dmPermissionPath(f.bob.ID), f.rootTok, `{"dm_allowed":false}`, 200, f.bob.ID},
		{"server off", server, f.rootTok, `{"dms_enabled":false}`, 200, everyone},
		{"server off again", server, f.rootTok, `{"dms_enabled":false}`, 200, nobody},
		{"server on", server, f.rootTok, `{"dms_enabled":true}`, 200, everyone},
		{"server on again", server, f.rootTok, `{"dms_enabled":true}`, 200, nobody},
		{"no such person", dmPermissionPath(987654), f.rootTok, `{"dm_allowed":false}`, 404, nobody},
		{"an agent", dmPermissionPath(f.bot.ID), f.rootTok, `{"dm_allowed":false}`, 409, nobody},
		{"a malformed body", dmPermissionPath(f.alice.ID), f.rootTok, `{}`, 400, nobody},
		{"a member asks for one person", dmPermissionPath(f.alice.ID), f.bobTok, `{"dm_allowed":false}`, 403, nobody},
		{"a member asks for the server", server, f.bobTok, `{"dms_enabled":false}`, 403, nobody},
	}
	for _, st := range steps {
		if rec := f.do(t, "PUT", st.path, st.token, st.body); rec.Code != st.status {
			t.Fatalf("%s = %d %s, want %d", st.name, rec.Code, rec.Body, st.status)
		}
		hears := func(id int64) bool { return st.hears == everyone || st.hears == id }
		for id, sub := range idle {
			if got := sub.takeDMSettings(); got != hears(id) {
				t.Errorf("%s: principal %d owed = %v, want %v", st.name, id, got, hears(id))
			}
			if woken := sub.drained(); woken != hears(id) {
				t.Errorf("%s: principal %d woken = %v, want %v", st.name, id, woken, hears(id))
			}
		}
		// Read before the marker is sent: the two have no order of their own.
		// This is also what shows it is delivered with direct messages off.
		for _, s := range sockets {
			if hears(s.who) {
				s.c.expectDMSettings()
			}
		}
		// The blocks signal is the marker: dmFrameAccess, which refuses a DM
		// frame while direct messages are off, does not judge it.
		for id := range idle {
			f.srv.person.notifyBlocksChanged(id)
		}
		for _, sub := range idle {
			sub.takeBlocks()
			sub.drained()
		}
		for _, s := range sockets {
			t.Run(st.name+"/"+s.name, func(t *testing.T) {
				(&personClient{t: t, conn: s.c.conn}).expectBlocks()
			})
		}
	}
}

// Whoever hears the signal and asks at once reads the new state: it is sent
// after the write is committed.
func TestPersonStreamDMSettingsChangedIsCommitted(t *testing.T) {
	f := newPersonFixture(t)
	f.srv.relaxNotificationLimits()
	alice := dialPerson(t, wsTestServer(t, f.srv), f.aliceTok)
	alice.open()
	for i := range 6 {
		for _, step := range []struct {
			path, body string
			on         bool
		}{
			{dmPermissionPath(f.alice.ID), `{"dm_allowed":false}`, false},
			{dmPermissionPath(f.alice.ID), `{"dm_allowed":true}`, true},
			{"/v1/dms/settings", `{"dms_enabled":false}`, false},
			{"/v1/dms/settings", `{"dms_enabled":true}`, true},
		} {
			done := make(chan int, 1)
			go func() { done <- f.do(t, "PUT", step.path, f.rootTok, step.body).Code }()
			alice.expectDMSettings()
			rec := f.do(t, "GET", "/v1/dms/snapshot", f.aliceTok, "")
			if code := <-done; code != http.StatusOK {
				t.Fatalf("round %d: %s %s = %d", i, step.path, step.body, code)
			}
			var snap schema.DMSnapshotV1
			dmDecode(t, rec, &snap)
			if snap.DMsEnabled != step.on {
				t.Fatalf("round %d: after the signal of %s %s: dms_enabled = %v", i, step.path, step.body, snap.DMsEnabled)
			}
		}
	}
}

// Switches turned while a stream is opening, after it subscribed, are not
// lost: it sends one frame for all of them after its snapshots.
func TestPersonStreamDMSettingsChangedWhileOpening(t *testing.T) {
	tests := []struct {
		name   string
		bodies []string // the writes made while the snapshot is built
	}{
		{"one change", []string{"false"}},
		{"a burst is one frame", []string{"false", "true", "false", "true", "false"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPersonFixture(t)
			f.srv.relaxNotificationLimits()
			f.srv.dmSnapshotSource = func(ctx context.Context, id int64) (personDMSnapshot, error) {
				for _, on := range tt.bodies {
					if rec := f.do(t, "PUT", dmPermissionPath(f.alice.ID), f.rootTok, `{"dm_allowed":`+on+`}`); rec.Code != 200 {
						t.Errorf("%s = %d %s", on, rec.Code, rec.Body)
					}
					if rec := f.do(t, "PUT", "/v1/dms/settings", f.rootTok, `{"dms_enabled":`+on+`}`); rec.Code != 200 {
						t.Errorf("%s = %d %s", on, rec.Code, rec.Body)
					}
				}
				doc, err := f.srv.emptyDMSnapshot(ctx, id)
				return personDMSnapshot{doc: doc}, err
			}
			alice := dialPerson(t, wsTestServer(t, f.srv), f.aliceTok)
			alice.open()
			alice.expectDMSettings()
			f.srv.person.notifyBlocksChanged(f.alice.ID)
			alice.expectBlocks()
		})
	}
}

// Everybody means every person's socket, and a wrong id means nobody: a
// dropped socket is left alone, and a guest's would hear what a member's does
// if the route let one open it.
func TestDMSettingsSignalRecipients(t *testing.T) {
	f := newPersonFixture(t)
	guest := newGuest(t, f.srv, "", time.Hour, time.Hour, f.general.ID)
	tests := []struct {
		name   string
		notify func(h *personHub)
		want   map[string]bool
	}{
		{"one person", func(h *personHub) { h.notifyDMSettingsChanged(f.alice.ID) }, map[string]bool{"alice": true}},
		{"a guest", func(h *personHub) { h.notifyDMSettingsChanged(guest.Principal.ID) }, map[string]bool{"guest": true}},
		{"zero", func(h *personHub) { h.notifyDMSettingsChanged(0) }, nil},
		{"negative", func(h *personHub) { h.notifyDMSettingsChanged(-1) }, nil},
		{"everybody", (*personHub).notifyAllDMSettingsChanged, map[string]bool{"alice": true, "bob": true, "guest": true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newPersonHub()
			subs := map[string]*personSub{
				"alice":   h.subscribe(f.alice.ID, 0, "alice"),
				"bob":     h.subscribe(f.bob.ID, 0, "bob"),
				"guest":   h.subscribe(guest.Principal.ID, 0, "guest"),
				"dropped": h.subscribe(f.alice.ID, 0, "dropped"),
			}
			h.mu.Lock()
			subs["dropped"].gone = true
			h.mu.Unlock()
			tt.notify(h)
			tt.notify(h) // owed once, however often it changed
			for name, sub := range subs {
				if woken := sub.drained(); woken != tt.want[name] {
					t.Errorf("%s woken = %v, want %v", name, woken, tt.want[name])
				}
				if got := sub.takeDMSettings(); got != tt.want[name] {
					t.Errorf("%s owed = %v, want %v", name, got, tt.want[name])
				}
				if sub.takeDMSettings() {
					t.Errorf("%s is owed a second one", name)
				}
			}
		})
	}
}
