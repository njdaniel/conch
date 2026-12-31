package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

const temporaryRoomSettingsPath = "/v1/temporary-rooms/settings"

// TestTemporaryRoomSettingsRoute: who reads and who writes the settings, by
// every caller class, that a refusal changes nothing, and that a new server
// has the feature off. The permission removed between the guard and the write
// is in TestAuthorityWriteRechecksPermissionInTx.
func TestTemporaryRoomSettingsRoute(t *testing.T) {
	off := schema.TemporaryRoomSettingsV1{Enabled: false, GraceSeconds: 60}
	on := schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 60}
	for _, tt := range []struct {
		name  string
		token func(f *channelV1Fixture) string
		// grant gives operators change_server_settings, which they lack by
		// default.
		grant            bool
		getStatus        int
		putStatus        int
		getCode, putCode string
		permission       schema.Permission
	}{
		{name: "owner", token: func(f *channelV1Fixture) string { return f.rootTok }, getStatus: 200, putStatus: 200},
		{name: "operator holding change_server_settings", token: func(f *channelV1Fixture) string { return f.opTok }, grant: true, getStatus: 200, putStatus: 200},
		{name: "operator without it", token: func(f *channelV1Fixture) string { return f.opTok }, getStatus: 200,
			putStatus: 403, putCode: schema.ErrorCodePermissionDenied, permission: schema.PermChangeServerSettings},
		{name: "channel manager", token: func(f *channelV1Fixture) string { return f.member2Tok }, getStatus: 403, getCode: "forbidden", putStatus: 403, putCode: "forbidden"},
		{name: "member", token: func(f *channelV1Fixture) string { return f.memberTok }, getStatus: 403, getCode: "forbidden", putStatus: 403, putCode: "forbidden"},
		{name: "guest", token: func(f *channelV1Fixture) string { return f.guestTok }, getStatus: 403, getCode: "forbidden", putStatus: 403, putCode: "forbidden"},
		{name: "agent", token: func(f *channelV1Fixture) string { return f.agTok }, getStatus: 403, getCode: "forbidden", putStatus: 403, putCode: "forbidden"},
		{name: "nobody", token: func(*channelV1Fixture) string { return "" }, getStatus: 401, getCode: "unauthenticated", putStatus: 401, putCode: "unauthenticated"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newChannelV1Fixture(t)
			if tt.grant {
				grantOperators(t, f, schema.PermChangeServerSettings)
			}
			rec := f.do(t, http.MethodGet, temporaryRoomSettingsPath, tt.token(f), "")
			if tt.getCode != "" {
				assertErrorBody(t, rec, tt.getStatus, tt.getCode)
			} else if got := settingsAnswer(t, rec, tt.putStatus == http.StatusOK); rec.Code != tt.getStatus || got != off {
				t.Errorf("GET = %d %+v, want %d %+v", rec.Code, got, tt.getStatus, off)
			}
			before := len(f.audit(t))
			rec = f.do(t, http.MethodPut, temporaryRoomSettingsPath, tt.token(f), `{"enabled":true}`)
			want := on
			if tt.putCode != "" {
				want = off
				assertErrorBody(t, rec, tt.putStatus, tt.putCode)
				if e := decodeBody[schema.Error](t, rec); e.Permission != tt.permission {
					t.Errorf("the refusal names %q, want %q", e.Permission, tt.permission)
				}
				for _, e := range f.audit(t)[before:] {
					if e.Action == schema.AuditActionTemporaryRoomSettingsChanged {
						t.Errorf("a refused write is audited as a change: %+v", e)
					}
				}
			} else if got := settingsAnswer(t, rec, true); rec.Code != tt.putStatus || got != on {
				t.Errorf("PUT = %d %+v, want %d %+v", rec.Code, got, tt.putStatus, on)
			}
			if got, err := f.srv.store.TemporaryRoomSettings(context.Background()); err != nil || got != want {
				t.Errorf("stored %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

// settingsAnswer is the two settings of an answer of the route, once what it
// says besides them is checked: rooms are available, and none is open, which
// only a holder of change_server_settings is told (issue #3258).
func settingsAnswer(t *testing.T, rec *httptest.ResponseRecorder, told bool) schema.TemporaryRoomSettingsV1 {
	t.Helper()
	got := decodeBody[schema.TemporaryRoomSettingsV1](t, rec)
	if !got.Available || (got.RoomsOpen != nil) != told || told && *got.RoomsOpen != 0 {
		t.Errorf("the answer %+v, want available, and no room open told: %t", got, told)
	}
	got.Available, got.RoomsOpen = false, nil
	return got
}

// TestTemporaryRoomsOpenCount: how many rooms are open is told to a holder of
// change_server_settings with the settings, and to a holder of read_audit_log
// with the permission audit view, and to nobody else (issue #3258). It counts
// the live rooms only, invite-only ones included. A server whose LiveKit is gone
// answers the same: its switch still closes what is left.
func TestTemporaryRoomsOpenCount(t *testing.T) {
	f := newRoomRouteFixture(t)
	settings := func(tok string) schema.TemporaryRoomSettingsV1 {
		t.Helper()
		rec := f.do(t, http.MethodGet, temporaryRoomSettingsPath, tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET settings = %d %s", rec.Code, rec.Body)
		}
		return decodeBody[schema.TemporaryRoomSettingsV1](t, rec)
	}
	want := func(when string, n int64) {
		t.Helper()
		if got := settings(f.rootTok); !got.Available || got.RoomsOpen == nil || *got.RoomsOpen != n {
			t.Errorf("%s: settings = %+v, want available with %d rooms open", when, got, n)
		}
		page := permissionAuditPage(t, f.authFixture, f.rootTok, "?category=permissions&limit=1")
		if a := page.Activity; a == nil || a.TemporaryRoomsOpen == nil || *a.TemporaryRoomsOpen != n {
			t.Errorf("%s: activity = %+v, want %d rooms open", when, a, n)
		}
	}
	want("no room", 0)
	startRoom(t, f.authFixture, f.memberTok, "town-square", `{"name":"one"}`)
	second := startRoom(t, f.authFixture, f.carolTok, "town-square", `{"name":"two","access":"invite_only"}`)
	want("a public and an invite-only room", 2)

	// The number is not for everyone who may read the settings, and neither
	// the settings nor the view is a member's or a room owner's.
	if got := settings(f.opTok); !got.Available || got.RoomsOpen != nil {
		t.Errorf("an operator without change_server_settings reads %+v, want available and no number", got)
	}
	assertErrorBody(t, f.do(t, http.MethodGet, "/v1/audit/permissions", f.opTok, ""), http.StatusForbidden, schema.ErrorCodePermissionDenied)
	for _, tok := range []string{f.memberTok, f.member2Tok, f.guestTok, f.agTok} {
		assertErrorBody(t, f.do(t, http.MethodGet, temporaryRoomSettingsPath, tok, ""), http.StatusForbidden, "forbidden")
		if rec := f.do(t, http.MethodGet, "/v1/audit/permissions", tok, ""); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "temporary_rooms_open") {
			t.Errorf("the audit view = %d %s, want 403 and no count", rec.Code, rec.Body)
		}
	}

	if rec := f.do(t, http.MethodDelete, putRoomPath(second.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("end a room = %d %s", rec.Code, rec.Body)
	}
	want("one ended", 1)
	rec := f.do(t, http.MethodPut, temporaryRoomSettingsPath, f.rootTok, `{"enabled":false}`)
	if got := decodeBody[schema.TemporaryRoomSettingsV1](t, rec); rec.Code != http.StatusOK || got.Enabled || !got.Available || got.RoomsOpen == nil || *got.RoomsOpen != 0 {
		t.Errorf("switching off = %d %+v, want off with no room open", rec.Code, got)
	}
	want("switched off", 0)

	if rec := f.do(t, http.MethodPut, temporaryRoomSettingsPath, f.rootTok, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("switch on = %d %s", rec.Code, rec.Body)
	}
	startRoom(t, f.authFixture, f.memberTok, "town-square", `{"name":"three"}`)
	f.srv.lk = nil
	want("without LiveKit", 1)
}

// grantOperators gives the operator role perms, as the owner.
func grantOperators(t *testing.T, f *channelV1Fixture, perms ...schema.Permission) {
	t.Helper()
	ctx := context.Background()
	doc, err := f.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision}
	for _, p := range perms {
		req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: p, Role: schema.PermissionRoleOperator, Granted: true})
	}
	if _, err := f.srv.store.PutPermissions(ctx, principalActorOf(f.root.ID), f.root.ID, req, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// TestTemporaryRoomSettingsWrite: what a write takes, what it leaves alone,
// and that each change is one audit row that the permission audit shows
// under temporary_rooms and under all.
func TestTemporaryRoomSettingsWrite(t *testing.T) {
	f := newChannelV1Fixture(t)
	var details []string
	for _, tt := range []struct {
		body   string
		status int
		want   schema.TemporaryRoomSettingsV1
		detail string // "" for no audit row
	}{
		{`{"enabled":true}`, 200, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 60}, "enabled=true grace_seconds=60"},
		{`{"enabled":true}`, 200, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 60}, ""},
		{`{"grace_seconds":600}`, 200, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, "enabled=true grace_seconds=600"},
		{`{"grace_seconds":601}`, 400, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, ""},
		{`{"enabled":false,"grace_seconds":601}`, 400, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, ""},
		{`{"grace_seconds":0}`, 400, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, ""},
		{`{}`, 400, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, ""},
		{`null`, 400, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, ""},
		{`{"enabled":"yes"}`, 400, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, ""},
		{`{"enabled":false,"lobby":true}`, 400, schema.TemporaryRoomSettingsV1{Enabled: true, GraceSeconds: 600}, ""},
		{`{"enabled":false,"grace_seconds":1}`, 200, schema.TemporaryRoomSettingsV1{Enabled: false, GraceSeconds: 1}, "enabled=false grace_seconds=1"},
	} {
		rec := f.do(t, http.MethodPut, temporaryRoomSettingsPath, f.rootTok, tt.body)
		if tt.status != http.StatusOK {
			assertErrorBody(t, rec, tt.status, "invalid_request")
		} else if got := settingsAnswer(t, rec, true); rec.Code != http.StatusOK || got != tt.want {
			t.Errorf("PUT %s = %d %+v, want %+v", tt.body, rec.Code, got, tt.want)
		}
		if got, err := f.srv.store.TemporaryRoomSettings(context.Background()); err != nil || got != tt.want {
			t.Errorf("after %s stored %+v, %v; want %+v", tt.body, got, err, tt.want)
		}
		if tt.detail != "" {
			details = append([]string{tt.detail}, details...)
		}
	}
	for _, category := range []string{"temporary_rooms", "all"} {
		var got []string
		for _, e := range permissionAuditPage(t, f.authFixture, f.rootTok, "?category="+category).Events {
			if e.Action != schema.AuditActionTemporaryRoomSettingsChanged {
				continue
			}
			got = append(got, e.Detail)
			if e.Actor != principalActorOf(f.root.ID) || e.Subject != "server" {
				t.Errorf("%s: row by %q on %q, want the owner on the server", category, e.Actor, e.Subject)
			}
		}
		if !reflect.DeepEqual(got, details) {
			t.Errorf("%s shows %q, want %q", category, got, details)
		}
	}
}

// TestTemporaryRoomSettingsRecentAuth: a browser session writes the settings
// only with a recent proof, and reads them without.
func TestTemporaryRoomSettingsRecentAuth(t *testing.T) {
	f := newOperatorFixture(t)
	secret := f.enrolOperator(t, f.root.ID)
	_, token := f.operatorSession(t, secret)
	f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
	const body = `{"enabled":true}`
	if rec := f.do(t, http.MethodGet, temporaryRoomSettingsPath, token, ""); rec.Code != http.StatusOK {
		t.Errorf("GET without a recent proof = %d %s, want 200", rec.Code, rec.Body)
	}
	assertErrorBody(t, f.do(t, http.MethodPut, temporaryRoomSettingsPath, token, body), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	if got, err := f.srv.store.TemporaryRoomSettings(context.Background()); err != nil || got.Enabled {
		t.Errorf("after the refusal %+v, %v; want still off", got, err)
	}
	if rec := f.reauthOp(t, token, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
		t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodPut, temporaryRoomSettingsPath, token, body); rec.Code != http.StatusOK {
		t.Fatalf("PUT after reauth = %d %s", rec.Code, rec.Body)
	}
}

// With authentication off there is no caller to hold the permission: both
// routes refuse and nothing is written.
func TestTemporaryRoomSettingsAuthOff(t *testing.T) {
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthOff})
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		body := ""
		if method == http.MethodPut {
			body = `{"enabled":true}`
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(method, temporaryRoomSettingsPath, strings.NewReader(body)))
		assertErrorBody(t, rec, http.StatusUnauthorized, "unauthenticated")
	}
	if got, err := srv.store.TemporaryRoomSettings(context.Background()); err != nil || got.Enabled {
		t.Errorf("stored %+v, %v; want off", got, err)
	}
}

// The AI-admin door offers neither the settings route nor the lobby fields of
// the channel settings route.
func TestTemporaryRoomsNotThroughTheDoor(t *testing.T) {
	general := &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: 7, Name: "general"}
	checked := 0
	for _, e := range adminCatalog {
		if strings.Contains(e.pattern, "temporary-rooms") {
			t.Errorf("%s offers %s", e.action, e.pattern)
		}
		if e.pattern != "PUT /v1/channels/{id}/settings" || e.build == nil {
			continue
		}
		checked++
		for _, params := range []string{`{"temporary_room_lobby":true}`, `{"temporary_room_template":{}}`,
			`{"default":true,"temporary_room_lobby":true}`, `{"posting":"everyone","temporary_room_lobby":true}`} {
			req, _, refusal := e.build(context.WithValue(context.Background(), adminBuildingKey{}, e), nil, adminBuildInput{target: general, params: json.RawMessage(params)})
			if refusal == nil && strings.Contains(string(req.body), "temporary_room") {
				t.Errorf("%s with %s sends %s", e.action, params, req.body)
			}
		}
	}
	if checked < 5 {
		t.Errorf("only %d actions on the channel settings route were checked", checked)
	}
}

// TestLobbyMarking: marking and unmarking a lobby over the channel settings
// route. Only a public, live channel may be marked, judged by what the
// request leaves; a refusal writes nothing, not even the other fields of the
// request.
func TestLobbyMarking(t *testing.T) {
	ctx := context.Background()
	eight := int64(8)
	full := &schema.TemporaryRoomTemplateV1{NamePattern: "{owner}'s room", DefaultCapacity: &eight, DefaultAccess: schema.TemporaryRoomInviteOnly}
	type step struct {
		body   string
		status int
		code   string
		lobby  bool
		tmpl   *schema.TemporaryRoomTemplateV1
		// detail is the change's audit detail, "" for no change.
		detail string
	}
	for _, tt := range []struct {
		name    string
		private bool // the channel starts private
		steps   []step
	}{
		{name: "mark, repeat and unmark", steps: []step{
			{body: `{"temporary_room_lobby":true}`, status: 200, lobby: true, detail: "temporary_room_lobby=false->true"},
			{body: `{"temporary_room_lobby":true}`, status: 200, lobby: true},
			{body: `{"temporary_room_lobby":false}`, status: 200, detail: "temporary_room_lobby=true->false"},
			{body: `{"temporary_room_lobby":false}`, status: 200},
		}},
		{name: "the template", steps: []step{
			{body: `{"temporary_room_template":{"default_capacity":8}}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
			{body: `{"temporary_room_template":{}}`, status: 200},
			{body: `{"temporary_room_lobby":false,"temporary_room_template":{"default_capacity":8}}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
			{body: `{"temporary_room_lobby":true,"temporary_room_template":{"name_pattern":"{owner}'s room","default_capacity":8,"default_access":"invite_only"}}`, status: 200, lobby: true, tmpl: full,
				detail: `temporary_room_lobby=false->true temporary_room_template.name_pattern=""->"{owner}'s\x20room" temporary_room_template.default_capacity=none->8 temporary_room_template.default_access=none->invite_only`},
			{body: `{"temporary_room_template":{"default_capacity":25}}`, status: 200, lobby: true, tmpl: &schema.TemporaryRoomTemplateV1{DefaultCapacity: int64Ptr(25)},
				detail: `temporary_room_template.name_pattern="{owner}'s\x20room"->"" temporary_room_template.default_capacity=8->25 temporary_room_template.default_access=invite_only->none`},
			{body: `{"temporary_room_template":{"default_capacity":26}}`, status: 409, code: schema.ErrorCodeTemporaryRoomQuota, lobby: true, tmpl: &schema.TemporaryRoomTemplateV1{DefaultCapacity: int64Ptr(25)}},
			{body: `{"temporary_room_template":{"default_access":"public"}}`, status: 400, code: "invalid_request", lobby: true, tmpl: &schema.TemporaryRoomTemplateV1{DefaultCapacity: int64Ptr(25)}},
			{body: `{"temporary_room_lobby":false}`, status: 200, detail: "temporary_room_lobby=true->false temporary_room_template.default_capacity=25->none"},
		}},
		{name: "a private channel", private: true, steps: []step{
			{body: `{"temporary_room_lobby":true}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
			{body: `{"visibility":"public","temporary_room_lobby":true}`, status: 200, lobby: true, detail: "visibility=private->public temporary_room_lobby=false->true"},
		}},
		{name: "turned private in the same request", steps: []step{
			{body: `{"visibility":"private","temporary_room_lobby":true}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
		}},
		{name: "an archived channel", steps: []step{
			{body: `{"archived":true,"temporary_room_lobby":true}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
			{body: `{"archived":true}`, status: 200, detail: "archived=false->true"},
			{body: `{"temporary_room_lobby":true}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
			{body: `{"archived":false,"temporary_room_lobby":true}`, status: 200, lobby: true, detail: "archived=true->false temporary_room_lobby=false->true"},
		}},
		{name: "a lobby turned private stops being one", steps: []step{
			{body: `{"temporary_room_lobby":true,"temporary_room_template":{"default_capacity":8}}`, status: 200, lobby: true, tmpl: &schema.TemporaryRoomTemplateV1{DefaultCapacity: &eight},
				detail: "temporary_room_lobby=false->true temporary_room_template.default_capacity=none->8"},
			{body: `{"visibility":"private","temporary_room_lobby":true}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed, lobby: true, tmpl: &schema.TemporaryRoomTemplateV1{DefaultCapacity: &eight}},
			{body: `{"visibility":"private","temporary_room_template":{"default_capacity":8}}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed, lobby: true, tmpl: &schema.TemporaryRoomTemplateV1{DefaultCapacity: &eight}},
			{body: `{"posting":"managers"}`, status: 200, lobby: true, tmpl: &schema.TemporaryRoomTemplateV1{DefaultCapacity: &eight}, detail: "posting=everyone->managers"},
			{body: `{"visibility":"private"}`, status: 200, detail: "visibility=public->private temporary_room_lobby=true->false temporary_room_template.default_capacity=8->none"},
			{body: `{"temporary_room_template":{"default_capacity":8}}`, status: 409, code: schema.ErrorCodeTemporaryRoomNotAllowed},
			{body: `{"visibility":"public"}`, status: 200, detail: "visibility=private->public"},
		}},
		{name: "an archived lobby stops being one", steps: []step{
			{body: `{"temporary_room_lobby":true,"temporary_room_template":{"default_capacity":8}}`, status: 200, lobby: true, tmpl: &schema.TemporaryRoomTemplateV1{DefaultCapacity: &eight},
				detail: "temporary_room_lobby=false->true temporary_room_template.default_capacity=none->8"},
			{body: `{"archived":true}`, status: 200, detail: "archived=false->true temporary_room_lobby=true->false temporary_room_template.default_capacity=8->none"},
			{body: `{"archived":false}`, status: 200, detail: "archived=true->false"},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newChannelV1Fixture(t)
			id := f.pubJoined.ID
			if tt.private {
				id = f.chanA.ID
			}
			for _, st := range tt.steps {
				was, err := f.srv.store.ChannelByID(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				before := len(f.audit(t))
				rec := f.putSettings(t, id, st.body)
				if st.code != "" {
					assertErrorBody(t, rec, st.status, st.code)
				} else {
					if rec.Code != st.status {
						t.Fatalf("%s = %d %s, want %d", st.body, rec.Code, rec.Body, st.status)
					}
					ch := decodeBody[schema.ChannelSettingsResponseV1](t, rec).Channel
					if ch.TemporaryRoomLobby != st.lobby || !reflect.DeepEqual(ch.TemporaryRoomTemplate, st.tmpl) || ch.Temporary {
						t.Errorf("%s answers %+v", st.body, ch)
					}
				}
				now, err := f.srv.store.ChannelByID(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if now.TemporaryRoomLobby != st.lobby || !reflect.DeepEqual(now.TemporaryRoomTemplate, st.tmpl) {
					t.Errorf("after %s stored lobby %v template %+v, want %v %+v", st.body, now.TemporaryRoomLobby, now.TemporaryRoomTemplate, st.lobby, st.tmpl)
				}
				if st.code != "" && !reflect.DeepEqual(now, was) {
					t.Errorf("%s was refused but changed the channel: %+v -> %+v", st.body, was, now)
				}
				var got []string
				for _, e := range f.audit(t)[before:] {
					if e.Action == store.AuditChannelSettingsChanged {
						got = append(got, e.Detail)
					}
				}
				if want := strings.Fields(st.detail); len(want) == 0 && len(got) != 0 || len(want) != 0 && (len(got) != 1 || got[0] != st.detail) {
					t.Errorf("%s audited %q, want %q", st.body, got, st.detail)
				}
			}
		})
	}
}

// TestLobbyMarkingCallers: only a holder of manage_channels marks a lobby.
func TestLobbyMarkingCallers(t *testing.T) {
	for _, c := range channelV1Callers {
		t.Run(c.name, func(t *testing.T) {
			f := newChannelV1Fixture(t)
			if c.restricted {
				f.withhold(t, schema.PermManageChannels)
			}
			allowed := c.name == "owner" || c.name == "operator"
			rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/%d/settings", f.pubJoined.ID), c.token(f), `{"temporary_room_lobby":true}`)
			if (rec.Code == http.StatusOK) != allowed || !allowed && rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
				t.Errorf("mark = %d %s, want allowed %v", rec.Code, rec.Body, allowed)
			}
			ch, err := f.srv.store.ChannelByID(context.Background(), f.pubJoined.ID)
			if err != nil || ch.TemporaryRoomLobby != allowed {
				t.Errorf("stored lobby %v, %v; want %v", ch.TemporaryRoomLobby, err, allowed)
			}
		})
	}
}

// TestLobbyCapacityFollowsTheLimit: a template's default_capacity is held to
// temporary_room_max_capacity as the owner and the host have it now, and the
// refusal names the limit and its value.
func TestLobbyCapacityFollowsTheLimit(t *testing.T) {
	f := newInviteFixture(t, Config{InviteAllowance: store.BoundOf(3), TemporaryRoomMaxCapacity: store.BoundOf(50)})
	ch, err := f.srv.store.CreateChannel(context.Background(), "rooms")
	if err != nil {
		t.Fatal(err)
	}
	put := func(body string) *httptest.ResponseRecorder {
		return f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/%d/settings", ch.ID), f.rootTok, body)
	}
	if rec := put(`{"visibility":"public","temporary_room_lobby":true}`); rec.Code != http.StatusOK {
		t.Fatalf("mark = %d %s", rec.Code, rec.Body)
	}
	for _, tt := range []struct {
		limit int64
		allow int64
	}{{40, 40}, {2, 2}, {0, 0}} {
		if code, e, _ := f.putLimits(t, f.rootTok, limitSet(schema.LimitTemporaryRoomMaxCapacity, tt.limit)); code != http.StatusOK {
			t.Fatalf("set the limit to %d = %d %+v", tt.limit, code, e)
		}
		if tt.allow > 0 {
			if rec := put(fmt.Sprintf(`{"temporary_room_template":{"default_capacity":%d}}`, tt.allow)); rec.Code != http.StatusOK {
				t.Errorf("capacity %d under a limit of %d = %d %s, want 200", tt.allow, tt.limit, rec.Code, rec.Body)
			}
		}
		rec := put(fmt.Sprintf(`{"temporary_room_template":{"default_capacity":%d}}`, tt.allow+1))
		assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeTemporaryRoomQuota)
		if want := fmt.Sprintf("temporary_room_max_capacity is %d", tt.limit); !strings.Contains(rec.Body.String(), want) {
			t.Errorf("refusal %s, want it to say %q", rec.Body, want)
		}
	}
}

// TestLobbyMarkOnOtherPaths: the ways to a channel's archive time and
// visibility besides a person's own call of the settings route. The AI-admin
// door archives a lobby or makes it private, which clears its mark and its
// template in the same audit row, and what it does afterwards brings neither
// back. A channel listed in open_channels must already be public and live, so
// listing and unlisting a lobby leaves it one. The host has no command that
// changes a channel, and nothing archives one by its age
// (TestChannelStateWriters in the store).
func TestLobbyMarkOnOtherPaths(t *testing.T) {
	const cleared = " temporary_room_lobby=true->false temporary_room_template.default_capacity=8->none"
	type act struct {
		name string
		do   func(t *testing.T, d *doorFixture, id int64)
		// lobby is whether the channel is one after it, detail the
		// channel_settings_changed row it writes, "" for none.
		lobby  bool
		detail string
	}
	door := func(action schema.AdminAction, params string) func(*testing.T, *doorFixture, int64) {
		return func(t *testing.T, d *doorFixture, id int64) {
			t.Helper()
			rec := d.do(t, http.MethodPost, "/v1/admin/actions", d.agentTok, submitBody(action, &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: id}, params, "test"))
			if rec.Code == http.StatusCreated {
				approval := decodeBody[schema.AdminActionResultV1](t, rec).ApprovalID
				d.decide(t, approval, "run")
				rec = d.run(t, approval, d.agentTok)
			}
			if res := decodeBody[schema.AdminActionResultV1](t, rec); rec.Code != http.StatusOK || res.HTTPStatus != http.StatusOK {
				t.Fatalf("%s = %d %s", action, rec.Code, rec.Body)
			}
		}
	}
	openChannels := func(status int, names ...string) func(*testing.T, *doorFixture, int64) {
		return func(t *testing.T, d *doorFixture, _ int64) {
			t.Helper()
			body, err := json.Marshal(map[string][]string{"open_channels": append([]string{}, names...)})
			if err != nil {
				t.Fatal(err)
			}
			if rec := d.do(t, http.MethodPut, "/v1/join/settings", d.rootTok, string(body)); rec.Code != status {
				t.Fatalf("open_channels %q = %d %s, want %d", names, rec.Code, rec.Body, status)
			}
		}
	}
	for _, tt := range []struct {
		name string
		acts []act
	}{
		{"the door makes it private and public", []act{
			{"private", door(schema.AdminActionSetChannelVisibility, `{"visibility":"private"}`), false, "visibility=public->private" + cleared},
			{"listing it is refused", openChannels(http.StatusConflict, "rooms"), false, ""},
			{"public", door(schema.AdminActionSetChannelVisibility, `{"visibility":"public"}`), false, "visibility=private->public"},
		}},
		{"the door makes it private, then default", []act{
			{"private", door(schema.AdminActionSetChannelVisibility, `{"visibility":"private"}`), false, "visibility=public->private" + cleared},
			{"public", door(schema.AdminActionSetChannelVisibility, `{"visibility":"public"}`), false, "visibility=private->public"},
			{"default", door(schema.AdminActionSetChannelDefault, `{"default":true}`), false, "default=false->true"},
		}},
		{"the door archives and restores it", []act{
			{"archive", door(schema.AdminActionArchiveChannel, ""), false, "archived=false->true" + cleared},
			{"listing it is refused", openChannels(http.StatusConflict, "rooms"), false, ""},
			{"restore", door(schema.AdminActionRestoreChannel, ""), false, "archived=true->false"},
		}},
		{"changes that leave it public and live", []act{
			{"default", door(schema.AdminActionSetChannelDefault, `{"default":true}`), true, "default=false->true"},
			{"not default", door(schema.AdminActionSetChannelDefault, `{"default":false}`), true, "default=true->false"},
			{"listed", openChannels(http.StatusOK, "rooms"), true, ""},
			{"unlisted", openChannels(http.StatusOK), true, ""},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			d := newDoorFixture(t, schema.PermManageChannels)
			ch, err := d.srv.store.CreateChannel(ctx, "rooms")
			if err != nil {
				t.Fatal(err)
			}
			if rec := d.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/%d/settings", ch.ID), d.rootTok,
				`{"visibility":"public","temporary_room_lobby":true,"temporary_room_template":{"default_capacity":8}}`); rec.Code != http.StatusOK {
				t.Fatalf("mark = %d %s", rec.Code, rec.Body)
			}
			for _, a := range tt.acts {
				before := len(d.audit(t))
				a.do(t, d, ch.ID)
				now, err := d.srv.store.ChannelByID(ctx, ch.ID)
				if err != nil {
					t.Fatal(err)
				}
				if now.TemporaryRoomLobby != a.lobby || (now.TemporaryRoomTemplate != nil) != a.lobby {
					t.Errorf("after %q: lobby %v, template %+v; want a lobby %v", a.name, now.TemporaryRoomLobby, now.TemporaryRoomTemplate, a.lobby)
				}
				var got []string
				for _, e := range d.audit(t)[before:] {
					if e.Action == store.AuditChannelSettingsChanged {
						got = append(got, e.Detail)
					}
				}
				if (a.detail == "") != (len(got) == 0) || len(got) > 1 || len(got) == 1 && got[0] != a.detail {
					t.Errorf("%q audited %q, want %q", a.name, got, a.detail)
				}
			}
		})
	}
}
