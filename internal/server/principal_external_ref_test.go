package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func createPrincipalExternalRefBody(t *testing.T, kind schema.PrincipalKind, name, ref string) string {
	t.Helper()
	return fmt.Sprintf(`{"kind":%s,"name":%s,"external_ref":%s}`, jsonString(t, string(kind)), jsonString(t, name), jsonString(t, ref))
}

func TestCreatePrincipalExternalRefValidation(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		status int
	}{
		{name: "omitted", body: `{"kind":"human","name":"omitted"}`, status: http.StatusCreated},
		{name: "null is absent", body: `{"kind":"human","name":"null-ref","external_ref":null}`, status: http.StatusCreated},
		{name: "printable ASCII", body: `{"kind":"agent","name":"ascii","external_ref":"!+&%25~"}`, status: http.StatusCreated},
		{name: "empty", body: `{"kind":"human","name":"empty","external_ref":""}`, status: http.StatusBadRequest},
		{name: "number", body: `{"kind":"human","name":"number","external_ref":12}`, status: http.StatusBadRequest},
		{name: "boolean", body: `{"kind":"human","name":"boolean","external_ref":true}`, status: http.StatusBadRequest},
		{name: "object", body: `{"kind":"human","name":"object","external_ref":{}}`, status: http.StatusBadRequest},
		{name: "array", body: `{"kind":"human","name":"array","external_ref":[]}`, status: http.StatusBadRequest},
		{name: "space", body: `{"kind":"human","name":"space","external_ref":"has space"}`, status: http.StatusBadRequest},
		{name: "control", body: `{"kind":"human","name":"control","external_ref":"line\nfeed"}`, status: http.StatusBadRequest},
		{name: "DEL", body: `{"kind":"human","name":"del","external_ref":"delete\u007f"}`, status: http.StatusBadRequest},
		{name: "non-ASCII", body: `{"kind":"human","name":"unicode","external_ref":"caf\u00e9"}`, status: http.StatusBadRequest},
		{name: "oversized", body: `{"kind":"human","name":"long","external_ref":"` + strings.Repeat("x", schema.MaxExternalRefBytes+1) + `"}`, status: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			before := countAction(f.audit(t), store.AuditPrincipalCreated)
			rec := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, tt.body)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.status, rec.Body)
			}
			if tt.status == http.StatusCreated {
				var response map[string]map[string]json.RawMessage
				if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if _, present := response["principal"]["external_ref"]; present {
					t.Errorf("create response carries external_ref: %s", rec.Body)
				}
				return
			}
			assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
			if got := countAction(f.audit(t), store.AuditPrincipalCreated); got != before {
				t.Errorf("invalid create wrote %d principal_created rows", got-before)
			}
		})
	}

	t.Run("maximum length", func(t *testing.T) {
		f := newAuthFixture(t, AuthRequired)
		body := createPrincipalExternalRefBody(t, schema.PrincipalHuman, "maximum", strings.Repeat("x", schema.MaxExternalRefBytes))
		if rec := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, body); rec.Code != http.StatusCreated {
			t.Errorf("status = %d, want 201: %s", rec.Code, rec.Body)
		}
	})
}

func TestCreatePrincipalExternalRefReplay(t *testing.T) {
	tests := []struct {
		name  string
		state string
	}{
		{name: "unchanged", state: "unchanged"},
		{name: "renamed", state: "renamed"},
		{name: "disabled", state: "disabled"},
		{name: "hidden", state: "hidden"},
		{name: "enabled after hide", state: "enabled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			ref := "provisioner:stable"
			firstRec := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "original", ref))
			if firstRec.Code != http.StatusCreated {
				t.Fatalf("first create = %d %s", firstRec.Code, firstRec.Body)
			}
			first := decodeBody[schema.CreatePrincipalResponse](t, firstRec).Principal
			wantName := "original"
			switch tt.state {
			case "renamed":
				wantName = "renamed"
				if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/name", first.ID), f.rootTok, `{"name":"renamed"}`); rec.Code != http.StatusOK {
					t.Fatalf("rename = %d %s", rec.Code, rec.Body)
				}
			case "disabled":
				if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/principals/%d/disable", first.ID), f.rootTok, ""); rec.Code != http.StatusOK {
					t.Fatalf("disable = %d %s", rec.Code, rec.Body)
				}
			case "hidden", "enabled":
				wantName = fmt.Sprintf("hidden-%d", first.ID)
				if rec := f.do(t, http.MethodPost, hidePath(first.ID), f.rootTok, ""); rec.Code != http.StatusOK {
					t.Fatalf("hide = %d %s", rec.Code, rec.Body)
				}
				if tt.state == "enabled" {
					if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/principals/%d/enable", first.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
						t.Fatalf("enable = %d %s", rec.Code, rec.Body)
					}
				}
			}
			if rec := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, `{"kind":"human","name":"claimed"}`); rec.Code != http.StatusCreated {
				t.Fatalf("claim name = %d %s", rec.Code, rec.Body)
			}
			e, err := f.srv.store.LastAuditEvent(context.Background(), store.AuditPrincipalCreated)
			if err != nil || e.Detail != "kind=human" {
				t.Errorf("unbound create audit = %+v, %v", e, err)
			}
			var boundAudit int
			for _, event := range f.audit(t) {
				if event.Action == store.AuditPrincipalCreated && event.Subject == fmt.Sprintf("principal:%d", first.ID) {
					boundAudit++
					if event.Detail != "kind=human external_ref_set=true" || strings.Contains(event.Detail, ref) {
						t.Errorf("bound create audit = %+v", event)
					}
				}
			}
			if boundAudit != 1 {
				t.Fatalf("bound create audit rows = %d, want 1", boundAudit)
			}

			sub := &eventsSub{hub: f.srv.events, principalID: f.alice.ID, human: true, wake: make(chan struct{}, 1)}
			f.srv.events.mu.Lock()
			f.srv.events.subs[sub] = struct{}{}
			f.srv.events.mu.Unlock()
			before := countAction(f.audit(t), store.AuditPrincipalCreated)
			replayRec := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "claimed", ref))
			if replayRec.Code != http.StatusOK {
				t.Fatalf("replay = %d %s, want 200", replayRec.Code, replayRec.Body)
			}
			replay := decodeBody[schema.CreatePrincipalResponse](t, replayRec).Principal
			if replay.ID != first.ID || replay.Name != wantName || replay.Kind != first.Kind || !replay.CreatedAt.Equal(first.CreatedAt) {
				t.Errorf("replay = %+v, want id %d kind %s name %q created_at %s", replay, first.ID, first.Kind, wantName, first.CreatedAt)
			}
			if got := countAction(f.audit(t), store.AuditPrincipalCreated); got != before {
				t.Errorf("replay wrote %d principal_created rows", got-before)
			}
			f.srv.events.mu.Lock()
			notified := sub.directoryChanged
			delete(f.srv.events.subs, sub)
			f.srv.events.mu.Unlock()
			if notified {
				t.Error("replay sent a directory notification")
			}
		})
	}
}

func TestCreatePrincipalExternalRefReplayByAnotherOperator(t *testing.T) {
	f := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
	const path = "/v0/principals"
	body := createPrincipalExternalRefBody(t, schema.PrincipalHuman, "provisioned", "provisioner:shared")
	first := f.do(t, http.MethodPost, path, f.rootTok, body)
	if first.Code != http.StatusCreated {
		t.Fatalf("first create = %d %s, want 201", first.Code, first.Body)
	}
	id := decodeBody[schema.CreatePrincipalResponse](t, first).Principal.ID

	before := len(f.audit(t))
	replay := f.do(t, http.MethodPost, path, f.opTok, body)
	if replay.Code != http.StatusOK {
		t.Fatalf("second operator's replay = %d %s, want 200", replay.Code, replay.Body)
	}
	if got := decodeBody[schema.CreatePrincipalResponse](t, replay).Principal.ID; got != id {
		t.Errorf("replay principal id = %d, want %d", got, id)
	}
	if got := len(f.audit(t)); got != before {
		t.Errorf("replay wrote %d audit rows, want 0", got-before)
	}

	f.cut(t)
	denied := f.do(t, http.MethodPost, path, f.opTok, body)
	assertErrorBody(t, denied, http.StatusForbidden, schema.ErrorCodePermissionDenied)
}

func TestCreatePrincipalExternalRefConflictAndLegacyNameRules(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	ref := "secret-ref-value"
	first := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "taken", ref))
	if first.Code != http.StatusCreated {
		t.Fatalf("first create = %d %s", first.Code, first.Body)
	}
	before := countAction(f.audit(t), store.AuditPrincipalCreated)
	conflict := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalAgent, "taken", ref))
	if got, want := conflict.Body.String(), "{\"code\":\"external_ref_conflict\",\"message\":\"external_ref is already assigned to a principal of a different kind\"}\n"; conflict.Code != http.StatusConflict || got != want {
		t.Errorf("conflict = %d %q, want 409 %q", conflict.Code, got, want)
	}
	if strings.Contains(conflict.Body.String(), ref) {
		t.Error("conflict echoes the reference")
	}
	if got := countAction(f.audit(t), store.AuditPrincipalCreated); got != before {
		t.Errorf("conflict wrote %d principal_created rows", got-before)
	}

	otherRef := "other-ref"
	duplicate := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "taken", otherRef))
	assertErrorBody(t, duplicate, http.StatusConflict, schema.ErrorCodePrincipalExists)
	available := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "available", otherRef))
	if available.Code != http.StatusCreated {
		t.Errorf("ref after a name refusal = %d %s", available.Code, available.Body)
	}

	reservedRef := "reserved-ref"
	reserved := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "hidden-99", reservedRef))
	assertErrorBody(t, reserved, http.StatusConflict, schema.ErrorCodePrincipalExists)
	invalidRef := "invalid-name-ref"
	invalid := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "\u200b", invalidRef))
	assertErrorBody(t, invalid, http.StatusBadRequest, "invalid_request")
	for _, freeRef := range []string{reservedRef, invalidRef} {
		rec := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "free-"+strings.TrimSuffix(freeRef, "-ref"), freeRef))
		if rec.Code != http.StatusCreated {
			t.Errorf("ref %q remained claimed: %d %s", freeRef, rec.Code, rec.Body)
		}
	}
}

func TestCreatePrincipalExternalRefConcurrent(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	before := countAction(f.audit(t), store.AuditPrincipalCreated)
	ref := "concurrent-create"
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for _, name := range []string{"concurrent-one", "concurrent-two"} {
		body := createPrincipalExternalRefBody(t, schema.PrincipalAgent, name, ref)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/v0/principals", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+f.rootTok)
			rec := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(rec, req)
			responses <- rec
		}()
	}
	close(start)
	wg.Wait()
	close(responses)

	var ids []int64
	var statuses []int
	for rec := range responses {
		statuses = append(statuses, rec.Code)
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Errorf("concurrent status = %d %s", rec.Code, rec.Body)
			continue
		}
		ids = append(ids, decodeBody[schema.CreatePrincipalResponse](t, rec).Principal.ID)
	}
	if len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("concurrent ids = %v, statuses %v; want one stable id", ids, statuses)
	}
	if (statuses[0] != http.StatusCreated || statuses[1] != http.StatusOK) && (statuses[0] != http.StatusOK || statuses[1] != http.StatusCreated) {
		t.Errorf("statuses = %v, want 201 and 200", statuses)
	}
	if got := countAction(f.audit(t), store.AuditPrincipalCreated); got != before+1 {
		t.Errorf("concurrent principal_created rows = %d, want 1", got-before)
	}
}

func TestListPrincipalsExternalRefRoute(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	create := func(kind schema.PrincipalKind, name, ref string) schema.PrincipalV0 {
		t.Helper()
		rec := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, kind, name, ref))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", name, rec.Code, rec.Body)
		}
		return decodeBody[schema.CreatePrincipalResponse](t, rec).Principal
	}
	punctuatedRef := "prov+&%=:/?"
	active := create(schema.PrincipalHuman, "lookup-active", punctuatedRef)
	disabledRef := "lookup-disabled"
	disabled := create(schema.PrincipalAgent, "lookup-disabled", disabledRef)
	if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/principals/%d/disable", disabled.ID), f.rootTok, ""); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	hiddenRef := "lookup-hidden"
	hidden := create(schema.PrincipalHuman, "person-to-hide", hiddenRef)
	if rec := f.do(t, http.MethodPost, hidePath(hidden.ID), f.rootTok, ""); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}

	get := func(rawQuery string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/principals", nil)
		req.URL.RawQuery = rawQuery
		req.Header.Set("Authorization", "Bearer "+f.rootTok)
		rec := httptest.NewRecorder()
		f.srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	tests := []struct {
		name    string
		query   string
		wantIDs []int64
		wantRef string
	}{
		{name: "punctuation exact", query: url.Values{"external_ref": {punctuatedRef}}.Encode(), wantIDs: []int64{active.ID}, wantRef: punctuatedRef},
		{name: "disabled included", query: url.Values{"external_ref": {disabledRef}}.Encode(), wantIDs: []int64{disabled.ID}, wantRef: disabledRef},
		{name: "hidden included by default", query: url.Values{"external_ref": {hiddenRef}}.Encode(), wantIDs: []int64{hidden.ID}, wantRef: hiddenRef},
		{name: "hidden state included", query: url.Values{"external_ref": {hiddenRef}, "state": {"hidden"}}.Encode(), wantIDs: []int64{hidden.ID}, wantRef: hiddenRef},
		{name: "active state narrows hidden out", query: url.Values{"external_ref": {hiddenRef}, "state": {"active"}}.Encode(), wantIDs: []int64{}},
		{name: "disabled state excludes hidden", query: url.Values{"external_ref": {hiddenRef}, "state": {"disabled"}}.Encode(), wantIDs: []int64{}},
		{name: "kind narrows", query: url.Values{"external_ref": {punctuatedRef}, "kind": {"agent"}}.Encode(), wantIDs: []int64{}},
		{name: "name prefix narrows", query: url.Values{"external_ref": {punctuatedRef}, "name_prefix": {"other"}}.Encode(), wantIDs: []int64{}},
		{name: "before excludes", query: url.Values{"external_ref": {punctuatedRef}, "before": {fmt.Sprint(active.ID)}}.Encode(), wantIDs: []int64{}},
		{name: "before includes", query: url.Values{"external_ref": {punctuatedRef}, "before": {fmt.Sprint(active.ID + 1)}}.Encode(), wantIDs: []int64{active.ID}, wantRef: punctuatedRef},
		{name: "case sensitive no match", query: url.Values{"external_ref": {strings.ToUpper(punctuatedRef)}}.Encode(), wantIDs: []int64{}},
		{name: "no match", query: "external_ref=not-bound", wantIDs: []int64{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := get(tt.query)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d %s", rec.Code, rec.Body)
			}
			response := decodeBody[schema.ListPrincipalsResponseV1](t, rec)
			if response.NextBefore != 0 || strings.Contains(rec.Body.String(), "next_before") {
				t.Errorf("exact lookup has next_before: %s", rec.Body)
			}
			if response.Principals == nil {
				t.Error("principals is null, want an array")
			}
			if got := adminIDs(response.Principals); fmt.Sprint(got) != fmt.Sprint(tt.wantIDs) {
				t.Errorf("ids = %v, want %v; body %s", got, tt.wantIDs, rec.Body)
			}
			for _, p := range response.Principals {
				if p.ExternalRef != tt.wantRef {
					t.Errorf("external_ref = %q, want %q", p.ExternalRef, tt.wantRef)
				}
			}
		})
	}

	t.Run("ordinary direct REST list projects refs", func(t *testing.T) {
		rec := get("")
		response := decodeBody[schema.ListPrincipalsResponseV1](t, rec)
		refs := map[string]bool{}
		for _, p := range response.Principals {
			refs[p.ExternalRef] = true
		}
		if rec.Code != http.StatusOK || !refs[punctuatedRef] || !refs[disabledRef] {
			t.Errorf("ordinary list = %d %s", rec.Code, rec.Body)
		}
		if refs[hiddenRef] {
			t.Errorf("ordinary default list includes the hidden ref: %s", rec.Body)
		}
	})

	invalid := []string{
		"external_ref=",
		"external_ref",
		"external_ref=one&external_ref=two",
		"external_ref=valid&external_ref=",
		"external_ref=has+space",
		"external_ref=%00",
		"external_ref=%7f",
		"external_ref=caf%C3%A9",
		"external_ref=%ZZ",
		"external_ref=" + strings.Repeat("x", schema.MaxExternalRefBytes+1),
	}
	for _, query := range invalid {
		t.Run("invalid/"+query, func(t *testing.T) {
			rec := get(query)
			assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
			if strings.Contains(rec.Body.String(), "principals") {
				t.Errorf("invalid query returned a list: %s", rec.Body)
			}
		})
	}
}

func TestPrincipalExternalRefAuthorizationPrecedesProcessing(t *testing.T) {
	for _, tt := range []struct {
		name       string
		caller     string
		restricted bool
		status     int
		code       string
	}{
		{name: "member", caller: "member", status: http.StatusForbidden, code: "forbidden"},
		{name: "agent", caller: "agent", status: http.StatusForbidden, code: "forbidden"},
		{name: "guest", caller: "guest", status: http.StatusForbidden, code: "forbidden"},
		{name: "operator without manage_members", caller: "operator", restricted: true, status: http.StatusForbidden, code: schema.ErrorCodePermissionDenied},
		{name: "unauthenticated", caller: "", status: http.StatusUnauthorized, code: "unauthenticated"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var f *authFixture
			tok := tt.caller
			if tt.restricted {
				rf := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
				rf.cut(t)
				f, tok = rf.authFixture, rf.opTok
			} else {
				f = newAuthFixture(t, AuthRequired)
				switch tt.caller {
				case "member":
					tok = f.aliceTok
				case "agent":
					tok = f.botTok
				case "guest":
					tok = newGuest(t, f.srv, "Pat", time.Hour, time.Hour).Token
				}
			}
			before := countAction(f.audit(t), store.AuditPrincipalCreated)
			body := `{"kind":"human","name":"forbidden","external_ref":""}`
			if tok == "" {
				body = "not JSON"
			}
			create := f.do(t, http.MethodPost, "/v0/principals", tok, body)
			assertErrorBody(t, create, tt.status, tt.code)
			if got := countAction(f.audit(t), store.AuditPrincipalCreated); got != before {
				t.Errorf("denied create wrote %d principal_created rows", got-before)
			}

			req := httptest.NewRequest(http.MethodGet, "/v1/principals", nil)
			req.URL.RawQuery = "external_ref=%ZZ"
			if tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
			rec := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(rec, req)
			assertErrorBody(t, rec, tt.status, tt.code)
		})
	}
}

func TestPrincipalExternalRefOnlyInDirectAdminList(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	ctx := context.Background()
	ref := "exposure-secret-ref"
	createdRec := f.do(t, http.MethodPost, "/v0/principals", f.rootTok, createPrincipalExternalRefBody(t, schema.PrincipalHuman, "exposed", ref))
	created := decodeBody[schema.CreatePrincipalResponse](t, createdRec).Principal
	_, token, err := f.srv.store.CreateCredential(ctx, "system", created.ID, "exposure", nil)
	if err != nil {
		t.Fatal(err)
	}
	general, err := f.srv.store.ChannelByName(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.AddChannelMember(ctx, "system", general.ID, created.ID, 0); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, http.MethodPost, "/v1/sessions", token, `{"client":"exposure-test"}`); rec.Code != http.StatusCreated {
		t.Fatalf("session = %d %s", rec.Code, rec.Body)
	}

	assertOmitted := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code < 200 || rec.Code >= 300 {
			t.Errorf("%s = %d %s", what, rec.Code, rec.Body)
			return
		}
		if strings.Contains(rec.Body.String(), "external_ref") || strings.Contains(rec.Body.String(), ref) {
			t.Errorf("%s leaks the reference: %s", what, rec.Body)
		}
	}
	assertOmitted("whoami", f.do(t, http.MethodGet, "/v1/whoami", token, ""))
	assertOmitted("directory", f.do(t, http.MethodGet, "/v1/directory/members", f.rootTok, ""))
	assertOmitted("channel members", f.do(t, http.MethodGet, "/v1/channels/general/members", f.rootTok, ""))
	assertOmitted("rename", f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/name", created.ID), f.rootTok, `{"name":"renamed"}`))
	assertOmitted("role", f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/role", created.ID), f.rootTok, `{"role":"operator"}`))
	assertOmitted("hide", f.do(t, http.MethodPost, hidePath(created.ID), f.rootTok, ""))

	base := wsTestServer(t, f.srv)
	wsCtx, cancel := context.WithTimeout(ctx, eventsReadTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(wsCtx, base+"/v1/events/ws?channel=general", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + f.rootTok}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	_, raw, err := conn.Read(wsCtx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "external_ref") || strings.Contains(string(raw), ref) {
		t.Errorf("roster leaks the reference: %s", raw)
	}
}
