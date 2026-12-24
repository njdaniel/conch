package server

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// promote makes who an operator and returns them with their own operator
// sign-in. A promotion revokes the member's renewable sign-in (issue #3025),
// so the token is one shaped as the ordinary operator session a sign-in
// after the promotion mints: self-made, 12 hours, idle-bounded, never
// renewed. How that session is minted is tested in operator_auth_test.go.
func (f *dmFixture) promote(t *testing.T, who dmMember) dmMember {
	t.Helper()
	if _, err := f.srv.store.SetRole(t.Context(), fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, who.p.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.do(t, http.MethodGet, "/v1/whoami", who.tok, "").Code; got != http.StatusUnauthorized {
		t.Fatalf("the member's sign-in = %d after promotion, want 401", got)
	}
	exp := time.Now().Add(schema.OperatorSessionAbsoluteSeconds * time.Second)
	c, tok, err := f.srv.store.CreateCredential(t.Context(), "system", who.p.ID, store.OperatorSessionLabel, &exp)
	if err != nil {
		t.Fatal(err)
	}
	legacyExec(t, f.srv, "UPDATE credentials SET self_made = 1, issued_by = principal_id, idle_ms = ? WHERE id = ?",
		int64(schema.OperatorSessionIdleSeconds)*1000, c.ID)
	return dmMember{p: who.p, tok: tok}
}

func TestDMPreferencesRoutes(t *testing.T) {
	f := newDMFixture(t)
	alice, bob := f.join(t), f.join(t)
	const path = "/v1/dms/preferences"

	for _, tt := range []struct {
		name, method, query, token, body string
		want                             schema.DMAcceptPolicy
	}{
		{name: "default", method: http.MethodGet, token: alice.tok, want: schema.DMAcceptEveryone},
		{name: "share a channel", method: http.MethodPut, token: alice.tok, body: `{"accept":"shared_channel"}`, want: schema.DMAcceptSharedChannel},
		{name: "persisted", method: http.MethodGet, token: alice.tok, want: schema.DMAcceptSharedChannel},
		{name: "other member", method: http.MethodGet, token: bob.tok, want: schema.DMAcceptEveryone},
		{name: "operator reads own preference", method: http.MethodGet, token: f.rootTok, query: fmt.Sprintf("?principal_id=%d", alice.p.ID), want: schema.DMAcceptEveryone},
		{name: "nobody", method: http.MethodPut, token: alice.tok, body: `{"accept":"nobody"}`, want: schema.DMAcceptNobody},
		{name: "everyone", method: http.MethodPut, token: alice.tok, body: `{"accept":"everyone"}`, want: schema.DMAcceptEveryone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(t, tt.method, path+tt.query, tt.token, tt.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s = %d %s", tt.method, path, rec.Code, rec.Body)
			}
			var got schema.DMPreferencesV1
			dmDecode(t, rec, &got)
			if got.Accept != tt.want {
				t.Errorf("accept = %q, want %q", got.Accept, tt.want)
			}
		})
	}
	for _, body := range []string{`{}`, `null`, `{"accept":null}`, `{"accept":"friends"}`, `{"accept":"nobody"}{}`,
		fmt.Sprintf(`{"accept":"nobody","principal_id":%d}`, bob.p.ID)} {
		t.Run(body, func(t *testing.T) {
			f.wantError(t, f.do(t, http.MethodPut, path, alice.tok, body), http.StatusBadRequest, "invalid_request")
		})
	}
}

func TestDMServerSettingsRoutes(t *testing.T) {
	f := newDMFixture(t)
	operator := f.promote(t, f.join(t))
	const path = "/v1/dms/settings"
	_, actAs, err := f.srv.store.CreateCredential(t.Context(), fmt.Sprintf("principal:%d", f.root.ID), operator.p.ID, "act as operator", nil)
	if err != nil {
		t.Fatal(err)
	}
	member := f.join(t)
	before := countAction(f.audit(t), store.AuditDMSettingsChanged)
	for _, tt := range []struct {
		name, method, token, body, code string
		status                          int
		wantOn                          bool
	}{
		{"default", http.MethodGet, f.rootTok, "", "", http.StatusOK, true},
		{"operator can read", http.MethodGet, operator.tok, "", "", http.StatusOK, true},
		{"operator lacks grant", http.MethodPut, operator.tok, `{"dms_enabled":false}`, schema.ErrorCodePermissionDenied, http.StatusForbidden, false},
		{"member cannot read", http.MethodGet, member.tok, "", "forbidden", http.StatusForbidden, false},
		{"member cannot write", http.MethodPut, member.tok, `{"dms_enabled":false}`, "forbidden", http.StatusForbidden, false},
		{"turn off", http.MethodPut, f.rootTok, `{"dms_enabled":false}`, "", http.StatusOK, false},
		{"read off", http.MethodGet, f.rootTok, "", "", http.StatusOK, false},
		{"repeat off", http.MethodPut, f.rootTok, `{"dms_enabled":false}`, "", http.StatusOK, false},
		{"turn on", http.MethodPut, f.rootTok, `{"dms_enabled":true}`, "", http.StatusOK, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(t, tt.method, path, tt.token, tt.body)
			if tt.code != "" {
				f.wantError(t, rec, tt.status, tt.code)
				return
			}
			if rec.Code != tt.status {
				t.Fatalf("%s %s = %d %s", tt.method, path, rec.Code, rec.Body)
			}
			var got schema.DMServerSettingsV1
			dmDecode(t, rec, &got)
			if got.DMsEnabled != tt.wantOn {
				t.Errorf("dms_enabled = %t, want %t", got.DMsEnabled, tt.wantOn)
			}
		})
	}
	for _, body := range []string{`{}`, `null`, `{"dms_enabled":null}`, `{"dms_enabled":"false"}`,
		`{"dms_enabled":false,"accept":"nobody"}`, `{"dms_enabled":false}{}`} {
		t.Run(body, func(t *testing.T) {
			f.wantError(t, f.do(t, http.MethodPut, path, f.rootTok, body), http.StatusBadRequest, "invalid_request")
		})
	}
	t.Run("act-as with the server settings grant", func(t *testing.T) {
		doc, err := f.srv.store.Permissions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		grant := schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: []schema.PermissionChangeV1{
			{Permission: schema.PermChangeServerSettings, Role: schema.PermissionRoleOperator, Granted: true},
		}}
		if rec := f.do(t, http.MethodPut, "/v1/permissions", f.rootTok, inviteJSON(t, grant)); rec.Code != http.StatusOK {
			t.Fatalf("grant change_server_settings = %d %s", rec.Code, rec.Body)
		}
		const off = `{"dms_enabled":false}`
		f.wantError(t, f.do(t, http.MethodPut, path, actAs, off), http.StatusForbidden, schema.ErrorCodeOwnSignInRequired)
		f.wantError(t, f.do(t, http.MethodGet, path, actAs, ""), http.StatusForbidden, schema.ErrorCodeOwnSignInRequired)
		f.wantError(t, f.do(t, http.MethodPut, path, operator.tok, off), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	})
	if got := countAction(f.audit(t), store.AuditDMSettingsChanged) - before; got != 2 {
		t.Errorf("switch changes wrote %d audit events, want 2", got)
	}
}

func TestDMServerSettingsRequiresRecentAuth(t *testing.T) {
	f := newOperatorFixture(t)
	secret := f.enrolOperator(t, f.root.ID)
	_, token := f.operatorSession(t, secret)
	f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
	const body = `{"dms_enabled":false}`
	const path = "/v1/dms/settings"
	assertErrorBody(t, f.do(t, http.MethodPut, path, token, body), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	if rec := f.reauthOp(t, token, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
		t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodPut, path, token, body); rec.Code != http.StatusOK {
		t.Fatalf("settings after reauth = %d %s", rec.Code, rec.Body)
	}
}

func TestDMPermissionRoute(t *testing.T) {
	f := newDMFixture(t)
	target := f.join(t)
	operator := f.promote(t, f.join(t))
	path := fmt.Sprintf("/v1/principals/%d/dm-permission", target.p.ID)
	rootActor := fmt.Sprintf("principal:%d", f.root.ID)
	_, actAs, err := f.srv.store.CreateCredential(t.Context(), rootActor, operator.p.ID, "act as operator", nil)
	if err != nil {
		t.Fatal(err)
	}
	const off = `{"dm_allowed":false}`
	const on = `{"dm_allowed":true}`
	t.Run("member", func(t *testing.T) {
		f.wantError(t, f.do(t, http.MethodPut, path, target.tok, off), http.StatusForbidden, "forbidden")
	})
	t.Run("act-as operator with grant", func(t *testing.T) {
		f.wantError(t, f.do(t, http.MethodPut, path, actAs, off), http.StatusForbidden, schema.ErrorCodeOwnSignInRequired)
	})
	t.Run("operator without grant", func(t *testing.T) {
		doc, err := f.srv.store.Permissions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		req := schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: []schema.PermissionChangeV1{
			{Permission: schema.PermManageMembers, Role: schema.PermissionRoleOperator, Granted: false},
			{Permission: schema.PermActAsMembers, Role: schema.PermissionRoleOperator, Granted: false},
		}}
		if rec := f.do(t, http.MethodPut, "/v1/permissions", f.rootTok, inviteJSON(t, req)); rec.Code != http.StatusOK {
			t.Fatalf("remove manage_members grant = %d %s", rec.Code, rec.Body)
		}
		f.wantError(t, f.do(t, http.MethodPut, path, operator.tok, off), http.StatusForbidden, schema.ErrorCodePermissionDenied)
	})
	t.Run("agent target", func(t *testing.T) {
		agentPath := fmt.Sprintf("/v1/principals/%d/dm-permission", f.bot.ID)
		f.wantError(t, f.do(t, http.MethodPut, agentPath, f.rootTok, off), http.StatusConflict, schema.ErrorCodeNotAPerson)
	})
	for _, body := range []string{`{}`, `null`, `{"dm_allowed":null}`, `{"dm_allowed":"false"}`,
		`{"dm_allowed":false,"principal_id":1}`, `{"dm_allowed":false}{}`} {
		t.Run(body, func(t *testing.T) {
			f.wantError(t, f.do(t, http.MethodPut, path, f.rootTok, body), http.StatusBadRequest, "invalid_request")
		})
	}

	// Give the target a counterparty whose identity must stay out of the audit.
	peer := f.join(t)
	f.mustOpen(t, target, peer.p.ID)
	var changes []store.AuditEvent
	for _, tc := range []struct {
		name, body       string
		allowed, changed bool
	}{
		{"turn off", off, false, true},
		{"repeat off", off, false, false},
		{"turn on", on, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(t, http.MethodPut, path, f.rootTok, tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("switch = %d %s, want 200", rec.Code, rec.Body)
			}
			got := decodeBody[schema.DMPermissionResponseV1](t, rec)
			want := schema.DMPermissionResponseV1{PrincipalID: target.p.ID, DMAllowed: tc.allowed, Changed: tc.changed}
			if got != want {
				t.Errorf("switch = %+v, want %+v", got, want)
			}
		})
	}
	for _, event := range f.audit(t) {
		if event.Action == store.AuditDMPermissionChanged {
			changes = append(changes, event)
		}
	}
	if len(changes) != 2 {
		t.Fatalf("switch wrote %d audit events, want 2", len(changes))
	}
	for i, want := range []string{"dm_allowed=false", "dm_allowed=true"} {
		event := changes[i]
		if event.Actor != rootActor || event.Subject != fmt.Sprintf("principal:%d", target.p.ID) || event.Detail != want {
			t.Errorf("switch audit = %+v, want the operator, target and %q", event, want)
		}
	}
}

func TestDMPermissionRequiresRecentAuth(t *testing.T) {
	f := newOperatorFixture(t)
	secret := f.enrolOperator(t, f.root.ID)
	_, token := f.operatorSession(t, secret)
	f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
	const body = `{"dm_allowed":false}`
	path := fmt.Sprintf("/v1/principals/%d/dm-permission", f.alice.ID)
	assertErrorBody(t, f.do(t, http.MethodPut, path, token, body), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	if rec := f.reauthOp(t, token, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
		t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodPut, path, token, body); rec.Code != http.StatusOK {
		t.Fatalf("switch after reauth = %d %s", rec.Code, rec.Body)
	}
}

func TestDMControlsEnforceSendAndEdit(t *testing.T) {
	for _, tt := range []struct {
		name, disable, enable, code string
		control                     func(*dmFixture, dmMember, dmMember) (path, token string)
	}{
		{"server switch", `{"dms_enabled":false}`, `{"dms_enabled":true}`, schema.ErrorCodeDMsOff,
			func(f *dmFixture, _, _ dmMember) (string, string) { return "/v1/dms/settings", f.rootTok }},
		{"recipient preference", `{"accept":"nobody"}`, `{"accept":"everyone"}`, schema.ErrorCodeContactUnavailable,
			func(_ *dmFixture, _, recipient dmMember) (string, string) {
				return "/v1/dms/preferences", recipient.tok
			}},
		{"author switch", `{"dm_allowed":false}`, `{"dm_allowed":true}`, schema.ErrorCodeDMsOff,
			func(f *dmFixture, author, _ dmMember) (string, string) {
				return fmt.Sprintf("/v1/principals/%d/dm-permission", author.p.ID), f.rootTok
			}},
		{"recipient switch", `{"dm_allowed":false}`, `{"dm_allowed":true}`, schema.ErrorCodeContactUnavailable,
			func(f *dmFixture, _, recipient dmMember) (string, string) {
				return fmt.Sprintf("/v1/principals/%d/dm-permission", recipient.p.ID), f.rootTok
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newDMFixture(t)
			author, recipient := f.join(t), f.join(t)
			path, token := tt.control(f, author, recipient)
			conv := f.mustOpen(t, author, recipient.p.ID)
			base := fmt.Sprintf("/v1/dms/%d/messages", conv.ID)
			sent := f.do(t, http.MethodPost, base, author.tok, `{"body":"original","client_nonce":"original"}`)
			if sent.Code != http.StatusCreated {
				t.Fatalf("initial send = %d %s", sent.Code, sent.Body)
			}
			msg := decodeBody[schema.PostDMMessageResponseV1](t, sent).Message
			item := fmt.Sprintf("%s/%d", base, msg.ID)
			set := func(body string) {
				t.Helper()
				if rec := f.do(t, http.MethodPut, path, token, body); rec.Code != http.StatusOK {
					t.Fatalf("set control = %d %s", rec.Code, rec.Body)
				}
			}
			const next = `{"body":"next","client_nonce":"next"}`
			const edit = `{"body":"edited"}`
			set(tt.disable)
			f.wantError(t, f.do(t, http.MethodPost, base, author.tok, next), http.StatusForbidden, tt.code)
			f.wantError(t, f.do(t, http.MethodPatch, item, author.tok, edit), http.StatusForbidden, tt.code)
			if rec := f.do(t, http.MethodGet, base, recipient.tok, ""); rec.Code != http.StatusOK {
				t.Fatalf("retained history = %d %s", rec.Code, rec.Body)
			}
			set(tt.enable)
			if rec := f.do(t, http.MethodPost, base, author.tok, next); rec.Code != http.StatusCreated {
				t.Fatalf("restored send = %d %s", rec.Code, rec.Body)
			}
			if rec := f.do(t, http.MethodPatch, item, author.tok, edit); rec.Code != http.StatusOK {
				t.Fatalf("restored edit = %d %s", rec.Code, rec.Body)
			}
		})
	}
}
