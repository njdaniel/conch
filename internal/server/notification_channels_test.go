package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Channel notification settings through the handlers (issue #1831): the
// shapes, the membership rule, the server's clock for a mute, and that the
// preferences' PUT, which a client that knows only policy and muted sends,
// never touches them.
func TestChannelNotificationRoutes(t *testing.T) {
	f := newDirectoryFixture(t)
	f.srv.relaxNotificationLimits()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := t0
	f.srv.now = func() time.Time { return clock }
	general := fmt.Sprintf("/v1/notifications/channels/%d", f.general.ID)
	secret, err := f.srv.store.CreateChannel(ctx, "secret-1831")
	if err != nil {
		t.Fatal(err)
	}
	secretPath := fmt.Sprintf("/v1/notifications/channels/%d", secret.ID)
	body := func(rec interface{ String() string }) string { return strings.TrimSpace(rec.String()) }

	t.Run("none yet: an empty list and the defaults, byte for byte", func(t *testing.T) {
		if rec := f.do(t, "GET", "/v1/notifications/channels", f.aliceTok, ""); rec.Code != 200 || body(rec.Body) != `{"channels":[],"limit":1000}` {
			t.Errorf("list = %d %s", rec.Code, rec.Body)
		}
		want := fmt.Sprintf(`{"channel_id":%d,"level":"default","muted":false}`, f.general.ID)
		if rec := f.do(t, "GET", general, f.aliceTok, ""); rec.Code != 200 || body(rec.Body) != want {
			t.Errorf("GET = %d %s, want %s", rec.Code, rec.Body, want)
		}
	})

	patches := []struct {
		name   string
		body   string
		status int
		want   string // the answer's fields after channel_id, when 200
	}{
		{"a level", `{"level":"mentions"}`, 200, `"level":"mentions","muted":false`},
		{"a timed mute keeps the level", `{"mute":"8h"}`, 200, `"level":"mentions","muted":true,"muted_until":"2026-12-09T20:00:00.000Z"`},
		{"a level keeps the mute", `{"level":"all"}`, 200, `"level":"all","muted":true,"muted_until":"2026-12-09T20:00:00.000Z"`},
		{"a length starts again from now", `{"mute":"15m"}`, 200, `"level":"all","muted":true,"muted_until":"2026-12-09T12:15:00.000Z"`},
		{"until lifted has no end", `{"mute":"indefinite"}`, 200, `"level":"all","muted":true`},
		{"both at once", `{"level":"off","mute":"off"}`, 200, `"level":"off","muted":false`},
		{"nothing", `{}`, 400, ""},
		{"an unknown level", `{"level":"loud"}`, 400, ""},
		{"none is not a level", `{"level":"none"}`, 400, ""},
		{"an unknown mute", `{"mute":"2h"}`, 400, ""},
		{"an unknown field", `{"level":"all","muted_until":"2027-01-01T00:00:00Z"}`, 400, ""},
		{"not JSON", `level=all`, 400, ""},
		{"an empty body", ``, 400, ""},
	}
	for _, tt := range patches {
		t.Run("PATCH "+tt.name, func(t *testing.T) {
			before := body(f.do(t, "GET", general, f.aliceTok, "").Body)
			rec := f.do(t, "PATCH", general, f.aliceTok, tt.body)
			if rec.Code != tt.status {
				t.Fatalf("PATCH = %d %s, want %d", rec.Code, rec.Body, tt.status)
			}
			after := body(f.do(t, "GET", general, f.aliceTok, "").Body)
			if tt.status != 200 {
				assertErrorBody(t, rec, 400, "invalid_request")
				if after != before {
					t.Errorf("a refused PATCH changed the settings: %s -> %s", before, after)
				}
				if strings.Contains(rec.Body.String(), "loud") {
					t.Errorf("the refusal echoes the value: %s", rec.Body)
				}
				return
			}
			want := fmt.Sprintf(`{"channel_id":%d,%s}`, f.general.ID, tt.want)
			if body(rec.Body) != want || after != want {
				t.Errorf("PATCH answered %s, GET %s; want %s", rec.Body, after, want)
			}
		})
	}

	t.Run("a mute ends by the server's clock", func(t *testing.T) {
		if rec := f.do(t, "PATCH", general, f.aliceTok, `{"level":"default","mute":"1h"}`); rec.Code != 200 {
			t.Fatal(rec.Body)
		}
		clock = t0.Add(time.Hour - time.Millisecond)
		if got := body(f.do(t, "GET", "/v1/notifications/channels", f.aliceTok, "").Body); !strings.Contains(got, `"muted":true`) {
			t.Errorf("before the end the list is %s", got)
		}
		clock = t0.Add(time.Hour)
		want := fmt.Sprintf(`{"channel_id":%d,"level":"default","muted":false}`, f.general.ID)
		if got := body(f.do(t, "GET", general, f.aliceTok, "").Body); got != want {
			t.Errorf("at the end GET = %s, want %s", got, want)
		}
		if got := body(f.do(t, "GET", "/v1/notifications/channels", f.aliceTok, "").Body); got != `{"channels":[],"limit":1000}` {
			t.Errorf("at the end the list is %s", got)
		}
		clock = t0
	})

	t.Run("an old-shape PUT after a new-shape PATCH erases nothing", func(t *testing.T) {
		if rec := f.do(t, "PATCH", general, f.aliceTok, `{"level":"all","mute":"indefinite"}`); rec.Code != 200 {
			t.Fatal(rec.Body)
		}
		before := body(f.do(t, "GET", "/v1/notifications/channels", f.aliceTok, "").Body)
		// Exactly what a client that knows only policy and muted sends.
		if rec := f.do(t, "PUT", "/v1/notifications/preferences", f.aliceTok, `{"policy":"off","muted":[],"preview":false,"quiet_when_unreachable":false}`); rec.Code != 200 {
			t.Fatal(rec.Body)
		}
		if after := body(f.do(t, "GET", "/v1/notifications/channels", f.aliceTok, "").Body); after != before || !strings.Contains(after, `"level":"all"`) {
			t.Errorf("the PUT changed the channel settings: %s -> %s", before, after)
		}
		// And the preferences never carry them.
		if got := f.do(t, "GET", "/v1/notifications/preferences", f.aliceTok, "").Body.String(); got != defaultPrefsJSON {
			t.Errorf("preferences = %s, want the defaults", got)
		}
	})

	t.Run("a channel the caller is not in is the same 404 as one that does not exist", func(t *testing.T) {
		ghost := "/v1/notifications/channels/987654"
		for _, m := range []struct{ method, body string }{{"GET", ""}, {"PATCH", `{"level":"all"}`}} {
			in := f.do(t, m.method, secretPath, f.aliceTok, m.body)
			none := f.do(t, m.method, ghost, f.aliceTok, m.body)
			assertErrorBody(t, in, http.StatusNotFound, "channel_not_found")
			if in.Body.String() != none.Body.String() || in.Code != none.Code {
				t.Errorf("%s: %d %s vs %d %s", m.method, in.Code, in.Body, none.Code, none.Body)
			}
		}
		_, cred, err := f.srv.store.ResolveCredentialDetail(ctx, f.aliceTok)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := f.srv.store.GetChannelNotifications(ctx, cred, secret.ID, t0); err != nil || got.Level != schema.NotificationLevelDefault || got.Muted {
			t.Errorf("a refused PATCH stored %+v (%v)", got, err)
		}
		for _, path := range []string{secretPath, ghost} {
			if rec := f.do(t, "DELETE", path, f.aliceTok, ""); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
				t.Errorf("DELETE %s = %d %s, want an empty 204", path, rec.Code, rec.Body)
			}
		}
	})

	t.Run("a malformed id is 400", func(t *testing.T) {
		for _, path := range []string{"/v1/notifications/channels/0", "/v1/notifications/channels/-1", "/v1/notifications/channels/general"} {
			assertErrorBody(t, f.do(t, "GET", path, f.aliceTok, ""), http.StatusBadRequest, "invalid_request")
		}
	})

	t.Run("they belong to the credential", func(t *testing.T) {
		_, second, err := f.srv.store.CreateCredential(ctx, "system", f.alice.ID, "second", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := body(f.do(t, "GET", "/v1/notifications/channels", second, "").Body); got != `{"channels":[],"limit":1000}` {
			t.Errorf("a second credential of alice's reads %s", got)
		}
		if got := body(f.do(t, "GET", "/v1/notifications/channels", f.rootTok, "").Body); got != `{"channels":[],"limit":1000}` {
			t.Errorf("another person reads %s", got)
		}
	})

	t.Run("DELETE returns the channel to the defaults", func(t *testing.T) {
		if rec := f.do(t, "DELETE", general, f.aliceTok, ""); rec.Code != http.StatusNoContent {
			t.Fatal(rec.Code, rec.Body)
		}
		want := fmt.Sprintf(`{"channel_id":%d,"level":"default","muted":false}`, f.general.ID)
		if got := body(f.do(t, "GET", general, f.aliceTok, "").Body); got != want {
			t.Errorf("after DELETE %s", got)
		}
	})

	t.Run("leaving the channel drops it from the list and closes the route", func(t *testing.T) {
		if rec := f.do(t, "PATCH", general, f.aliceTok, `{"level":"all"}`); rec.Code != 200 {
			t.Fatal(rec.Body)
		}
		if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.general.ID, f.alice.ID); err != nil {
			t.Fatal(err)
		}
		if got := body(f.do(t, "GET", "/v1/notifications/channels", f.aliceTok, "").Body); got != `{"channels":[],"limit":1000}` {
			t.Errorf("after leaving the list is %s", got)
		}
		assertErrorBody(t, f.do(t, "GET", general, f.aliceTok, ""), http.StatusNotFound, "channel_not_found")
	})

	t.Run("the limit answers 409 with its code", func(t *testing.T) {
		g := newDirectoryFixture(t)
		g.srv.relaxNotificationLimits()
		_, cred, err := g.srv.store.ResolveCredentialDetail(ctx, g.aliceTok)
		if err != nil {
			t.Fatal(err)
		}
		// Underneath the store, on a connection without foreign keys: the
		// channel ids need no channel for the count.
		legacyExec(t, g.srv, `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i + 1 < ?)
			INSERT INTO channel_notification_settings (credential_id, channel_id, level, muted, updated_at)
			SELECT ?, 500000 + i, 'off', 0, 0 FROM n`, schema.MaxChannelNotificationSettings, cred)
		assertErrorBody(t, g.do(t, "PATCH", fmt.Sprintf("/v1/notifications/channels/%d", g.general.ID), g.aliceTok, `{"level":"all"}`),
			http.StatusConflict, schema.ErrorCodeChannelNotificationsLimitReached)
	})
}

// The writes have their own bucket: a person going through channel menus
// does not spend the preferences' writes, and a loop meets the bound.
func TestChannelNotificationWriteLimit(t *testing.T) {
	f := newDirectoryFixture(t)
	path := fmt.Sprintf("/v1/notifications/channels/%d", f.general.ID)
	for i := range channelSettingsBurst {
		if rec := f.do(t, "PATCH", path, f.aliceTok, `{"level":"all"}`); rec.Code != 200 {
			t.Fatalf("write %d = %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := f.do(t, "PATCH", path, f.aliceTok, `{"level":"all"}`)
	assertErrorBody(t, rec, http.StatusTooManyRequests, "rate_limited")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	// The preferences' own writes are untouched.
	if rec := f.do(t, "PUT", "/v1/notifications/preferences", f.aliceTok, `{"policy":"all","muted":[]}`); rec.Code != 200 {
		t.Errorf("a preferences write after the channel burst = %d %s", rec.Code, rec.Body)
	}
}
