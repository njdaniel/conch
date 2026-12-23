package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// PUT /v1/permissions/setup (Permissions V2 B1b, issue #2675,
// docs/design/permissions-v2/03-design.md §4.1). Not approval-path.

// setupBody is a setup request's JSON.
func setupBody(t *testing.T, choice schema.SetupChoice, revision int64) string {
	t.Helper()
	b, err := json.Marshal(schema.PermissionsSetupRequestV1{Choice: choice, Revision: revision})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// cellRowCount counts the stored role_permissions rows of srv's database.
func cellRowCount(t *testing.T, srv *Server) int {
	t.Helper()
	path, ok := testDBPaths.Load(srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM role_permissions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// configurableCellCount is the number of cells of the catalog that are not
// fixed: what a setup choice writes a row for.
func configurableCellCount() int {
	n := 0
	for _, p := range schema.Permissions {
		for _, r := range []schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator} {
			if fixed, _ := p.Fixed(r); !fixed {
				n++
			}
		}
	}
	return n
}

// assertSetupPending holds a refused setup to having written nothing: the
// choice is pending, no cell row, no setup_chosen or permissions_changed.
func assertSetupPending(t *testing.T, f *authFixture) {
	t.Helper()
	if c, err := f.srv.store.SetupChoice(context.Background()); err != nil || c.Choice != schema.SetupChoicePending {
		t.Errorf("setup choice = %+v, %v; want pending", c, err)
	}
	if n := cellRowCount(t, f.srv); n != 0 {
		t.Errorf("%d cell rows, want none", n)
	}
	for _, action := range []string{schema.AuditActionSetupChosen, store.AuditPermissionsChanged} {
		if rows := auditRows(t, f, action); len(rows) != 0 {
			t.Errorf("%s rows %+v, want none", action, rows)
		}
	}
}

// TestPermissionsSetupRoute: the owner succeeds once; everyone else is
// refused, as are a stale revision and a malformed body, each writing
// nothing; open on a default server writes setup_chosen alone, restricted
// writes permissions_changed as well; afterwards every configurable cell has
// a row.
func TestPermissionsSetupRoute(t *testing.T) {
	type caller int
	const (
		root caller = iota
		own2
		op2
		alice
		bot
		nobody
	)
	for _, tt := range []struct {
		name     string
		who      caller
		body     func(t *testing.T) string
		wantCode int
		wantErr  string
		choice   schema.SetupChoice
	}{
		{name: "the owner chooses open", who: root, choice: schema.SetupChoiceOpen, wantCode: http.StatusOK},
		{name: "the owner chooses restricted", who: root, choice: schema.SetupChoiceRestricted, wantCode: http.StatusOK},
		{name: "a second owner chooses", who: own2, choice: schema.SetupChoiceRestricted, wantCode: http.StatusOK},
		{name: "an operator holding change_server_settings", who: op2, choice: schema.SetupChoiceOpen,
			wantCode: http.StatusForbidden, wantErr: "forbidden"},
		{name: "a member", who: alice, choice: schema.SetupChoiceOpen, wantCode: http.StatusForbidden, wantErr: "forbidden"},
		{name: "an agent", who: bot, choice: schema.SetupChoiceOpen, wantCode: http.StatusForbidden, wantErr: "forbidden"},
		{name: "no credential", who: nobody, choice: schema.SetupChoiceOpen, wantCode: http.StatusUnauthorized},
		{name: "a stale revision", who: root, choice: schema.SetupChoiceOpen,
			body:     func(t *testing.T) string { return setupBody(t, schema.SetupChoiceOpen, 9) },
			wantCode: http.StatusConflict, wantErr: schema.ErrorCodePermissionsStale},
		{name: "pending is not a choice", who: root,
			body:     func(*testing.T) string { return `{"choice":"pending","revision":1}` },
			wantCode: http.StatusBadRequest, wantErr: "invalid_request"},
		{name: "existing is not a choice", who: root,
			body:     func(*testing.T) string { return `{"choice":"existing","revision":1}` },
			wantCode: http.StatusBadRequest, wantErr: "invalid_request"},
		{name: "an unknown field", who: root,
			body:     func(*testing.T) string { return `{"choice":"open","revision":1,"preset":"group"}` },
			wantCode: http.StatusBadRequest, wantErr: "invalid_request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAdminFixture(t)
			ctx := context.Background()
			// op2 holds change_server_settings, which PUT /v1/permissions
			// would let write the member column: the setup route does not
			// rely on it.
			doc, err := f.srv.store.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tt.who == op2 {
				legacyExec(t, f.srv, `INSERT INTO role_permissions (role, permission, granted, updated_at)
					VALUES ('operator', 'change_server_settings', 1, 1)`)
				if ok, err := f.srv.store.Permitted(ctx, f.op2.ID, schema.PermChangeServerSettings); err != nil || !ok {
					t.Fatalf("op2 holds change_server_settings = %v, %v", ok, err)
				}
			}
			tok := map[caller]string{root: f.rootTok, own2: f.own2Tok, op2: f.op2Tok, alice: f.aliceTok, bot: f.botTok}[tt.who]
			body := setupBody(t, tt.choice, doc.Revision)
			if tt.body != nil {
				body = tt.body(t)
			}
			rec := f.do(t, http.MethodPut, "/v1/permissions/setup", tok, body)
			if rec.Code != tt.wantCode {
				t.Fatalf("PUT /v1/permissions/setup = %d %s, want %d", rec.Code, rec.Body, tt.wantCode)
			}
			if tt.wantCode != http.StatusOK {
				if tt.wantErr != "" {
					assertErrorBody(t, rec, tt.wantCode, tt.wantErr)
				}
				if tt.who == op2 {
					// Its one seeded row stays, and nothing more.
					if n := cellRowCount(t, f.srv); n != 1 {
						t.Errorf("%d cell rows, want the one seeded", n)
					}
					if c, err := f.srv.store.SetupChoice(ctx); err != nil || c.Choice != schema.SetupChoicePending {
						t.Errorf("setup choice = %+v, %v; want pending", c, err)
					}
					return
				}
				assertSetupPending(t, f.authFixture)
				return
			}
			resp := decodeBody[schema.PermissionsResponseV1](t, rec)
			if resp.SetupChoice != tt.choice {
				t.Errorf("answer setup_choice = %q, want %s", resp.SetupChoice, tt.choice)
			}
			// Open stores the Community profile, which no preset equals;
			// restricted the Private profile, the personal preset's column
			// (D-B6-2).
			wantPreset, wantProfile := schema.PermissionPreset(""), schema.ProfileCommunity
			if tt.choice == schema.SetupChoiceRestricted {
				wantPreset, wantProfile = schema.PresetPersonal, schema.ProfilePrivate
			}
			if resp.Preset != wantPreset || resp.Profile != wantProfile || len(resp.Profiles) != len(schema.MemberProfiles) {
				t.Errorf("answer preset %q profile %q (%d profiles), want %q %s", resp.Preset, resp.Profile, len(resp.Profiles), wantPreset, wantProfile)
			}
			if n := cellRowCount(t, f.srv); n != configurableCellCount() {
				t.Errorf("%d cell rows, want %d: one per configurable cell", n, configurableCellCount())
			}
			chosen := auditRows(t, f.authFixture, schema.AuditActionSetupChosen)
			owner := map[caller]store.Principal{root: f.root, own2: f.own2}[tt.who]
			if len(chosen) != 1 || chosen[0].Actor != fmt.Sprintf("principal:%d", owner.ID) ||
				!strings.HasPrefix(chosen[0].Detail, fmt.Sprintf("choice=%s;chosen_by=principal:%d;chosen_at=", tt.choice, owner.ID)) {
				t.Errorf("setup_chosen rows %+v", chosen)
			}
			changed := auditRows(t, f.authFixture, store.AuditPermissionsChanged)
			switch tt.choice {
			case schema.SetupChoiceOpen:
				// Community turns create_private_channels off and stores the
				// cap explicitly.
				if len(changed) != 1 || resp.Revision != 2 || !strings.Contains(changed[0].Detail, "member.create_private_channels=true->false") {
					t.Errorf("open on a default server: permissions_changed %+v, revision %d; want one and 2", changed, resp.Revision)
				}
			case schema.SetupChoiceRestricted:
				if len(changed) != 1 || resp.Revision != 2 {
					t.Errorf("restricted: permissions_changed %+v, revision %d; want one and 2", changed, resp.Revision)
				}
				if !strings.Contains(chosen[0].Detail, "member.see_member_directory") {
					t.Errorf("setup_chosen %q does not list the hidden directory", chosen[0].Detail)
				}
			}
			// Once: again, by either owner, with the current revision, is
			// 409 setup_already_chosen, and writes nothing more.
			for _, again := range []string{f.rootTok, f.own2Tok} {
				assertErrorBody(t, f.do(t, http.MethodPut, "/v1/permissions/setup", again,
					setupBody(t, schema.SetupChoiceOpen, resp.Revision)), http.StatusConflict, schema.ErrorCodeSetupAlreadyChosen)
			}
			if n := len(auditRows(t, f.authFixture, schema.AuditActionSetupChosen)); n != 1 {
				t.Errorf("%d setup_chosen rows after the second calls, want 1", n)
			}
		})
	}
}

// TestPermissionsSetupRefusesTheAIAdministrator: an AI administrator holding
// change_server_settings is refused directly, has no admin action that
// reaches the route, and is refused even in a context the door dispatched.
func TestPermissionsSetupRefusesTheAIAdministrator(t *testing.T) {
	d := newDoorFixture(t, schema.PermChangeServerSettings)
	assertErrorBody(t, d.do(t, http.MethodPut, "/v1/permissions/setup", d.agentTok, setupBody(t, schema.SetupChoiceOpen, 1)),
		http.StatusForbidden, "forbidden")
	if adminCatalogPatterns["PUT /v1/permissions/setup"] {
		t.Error("the admin door's catalog reaches the setup route")
	}
	// The handler itself, in the door's context, for the agent and for an
	// owner: refused, by the handler and by the store.
	for _, who := range []store.Principal{d.agent, d.root} {
		req := httptest.NewRequest(http.MethodPut, "/v1/permissions/setup", strings.NewReader(setupBody(t, schema.SetupChoiceOpen, 1)))
		req = req.WithContext(withAdminDispatch(withCaller(req.Context(), who), adminDispatch{pattern: "PUT /v1/permissions/setup"}))
		rec := httptest.NewRecorder()
		d.srv.handlePutPermissionsSetup(rec, req)
		assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
	}
	assertSetupPending(t, d.authFixture)
}

// TestPermissionsSetupAuthOff: with authentication off there is no caller,
// and the choice is an owner's, never the system's.
func TestPermissionsSetupAuthOff(t *testing.T) {
	f := newAuthFixture(t, AuthOff)
	rec := f.do(t, http.MethodPut, "/v1/permissions/setup", "", setupBody(t, schema.SetupChoiceOpen, 1))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("PUT /v1/permissions/setup with auth off = %d %s, want 401", rec.Code, rec.Body)
	}
	// A token sent anyway names no caller under --auth off.
	if rec := f.do(t, http.MethodPut, "/v1/permissions/setup", f.rootTok, setupBody(t, schema.SetupChoiceOpen, 1)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("with a token and auth off = %d %s, want 401", rec.Code, rec.Body)
	}
	assertSetupPending(t, f)
}

// TestPermissionsSetupRecentAuth: an owner's browser session with no recent
// proof is refused reauth_required; with a proof it chooses. A script
// credential is outside the class.
func TestPermissionsSetupRecentAuth(t *testing.T) {
	t.Run("a browser session", func(t *testing.T) {
		f := newOperatorFixture(t)
		secret := f.enrolOperator(t, f.root.ID)
		_, session := f.operatorSession(t, secret)
		f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
		assertErrorBody(t, f.send(t, http.MethodPut, "/v1/permissions/setup", session, setupBody(t, schema.SetupChoiceRestricted, 1), ""),
			http.StatusForbidden, schema.ErrorCodeReauthRequired)
		assertSetupPending(t, f.authFixture)
		if rec := f.reauthOp(t, session, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
			t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
		}
		if rec := f.send(t, http.MethodPut, "/v1/permissions/setup", session, setupBody(t, schema.SetupChoiceRestricted, 1), ""); rec.Code != http.StatusOK {
			t.Fatalf("with a proof = %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("a script credential", func(t *testing.T) {
		f := newOperatorFixture(t)
		if rec := f.send(t, http.MethodPut, "/v1/permissions/setup", f.rootTok, setupBody(t, schema.SetupChoiceRestricted, 1), ""); rec.Code != http.StatusOK {
			t.Fatalf("the script credential = %d %s", rec.Code, rec.Body)
		}
	})
}

// TestPermissionsSetupRace: two owners choosing at once over HTTP (open and
// open, open and restricted): exactly one 200, the other 409
// setup_already_chosen, and one setup_chosen row.
func TestPermissionsSetupRace(t *testing.T) {
	for _, pair := range [][2]schema.SetupChoice{
		{schema.SetupChoiceOpen, schema.SetupChoiceOpen},
		{schema.SetupChoiceOpen, schema.SetupChoiceRestricted},
		{schema.SetupChoiceRestricted, schema.SetupChoiceOpen},
	} {
		t.Run(string(pair[0])+"/"+string(pair[1]), func(t *testing.T) {
			for round := range 3 {
				f := newAdminFixture(t)
				toks := [2]string{f.rootTok, f.own2Tok}
				recs := make([]*httptest.ResponseRecorder, 2)
				var wg sync.WaitGroup
				start := make(chan struct{})
				for i, choice := range pair {
					body := setupBody(t, choice, 1)
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						req := httptest.NewRequest(http.MethodPut, "/v1/permissions/setup", strings.NewReader(body))
						req.Header.Set("Authorization", "Bearer "+toks[i])
						recs[i] = httptest.NewRecorder()
						f.srv.Handler().ServeHTTP(recs[i], req)
					}()
				}
				close(start)
				wg.Wait()
				codes := []int{recs[0].Code, recs[1].Code}
				slices.Sort(codes)
				if codes[0] != http.StatusOK || codes[1] != http.StatusConflict {
					t.Fatalf("round %d: answers %d %s / %d %s, want one 200 and one 409", round,
						recs[0].Code, recs[0].Body, recs[1].Code, recs[1].Body)
				}
				for _, rec := range recs {
					if rec.Code == http.StatusConflict {
						assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeSetupAlreadyChosen)
					}
				}
				if n := len(auditRows(t, f.authFixture, schema.AuditActionSetupChosen)); n != 1 {
					t.Errorf("round %d: %d setup_chosen rows, want 1", round, n)
				}
			}
		})
	}
}

// TestPermissionsSetupOwnerDemotedAfterGuard: an owner demoted between the
// route guard and the write is refused inside the write transaction, and
// nothing is written. The handler is called with the caller the guard saw.
func TestPermissionsSetupOwnerDemotedAfterGuard(t *testing.T) {
	f := newAdminFixture(t)
	ctx := context.Background()
	seen := f.own2 // as the guard read it: an owner
	no := false
	if _, err := f.srv.store.SetRole(ctx, "system", f.root.ID, f.own2.ID, store.RoleOperator, &no); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/v1/permissions/setup", strings.NewReader(setupBody(t, schema.SetupChoiceRestricted, 1)))
	req = req.WithContext(withCaller(req.Context(), seen))
	rec := httptest.NewRecorder()
	f.srv.handlePutPermissionsSetup(rec, req)
	assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
	assertSetupPending(t, f.authFixture)
	// And through the route, the demoted operator is refused by the guard.
	assertErrorBody(t, f.do(t, http.MethodPut, "/v1/permissions/setup", f.own2Tok, setupBody(t, schema.SetupChoiceRestricted, 1)),
		http.StatusForbidden, "forbidden")
	assertSetupPending(t, f.authFixture)
}

// TestPermissionsSetupClampsOpen: on a pending server whose operator
// use_camera cell is stored off (as migration 44 stores it), open clamps the
// member cell rather than refusing the owner with permissions_conflict; the
// answer shows the cell off and setup_chosen lists it.
func TestPermissionsSetupClampsOpen(t *testing.T) {
	f := newAdminFixture(t)
	legacyExec(t, f.srv, `INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES
		('member', 'use_camera', 0, 1), ('operator', 'use_camera', 0, 1)`)
	rec := f.do(t, http.MethodPut, "/v1/permissions/setup", f.rootTok, setupBody(t, schema.SetupChoiceOpen, 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("open = %d %s, want 200", rec.Code, rec.Body)
	}
	resp := decodeBody[schema.PermissionsResponseV1](t, rec)
	for _, row := range resp.Rows {
		if row.Permission == schema.PermUseCamera && (row.Member || row.Operator) {
			t.Errorf("use_camera = %+v, want off in both columns", row)
		}
	}
	chosen := auditRows(t, f.authFixture, schema.AuditActionSetupChosen)
	if len(chosen) != 1 || !strings.Contains(chosen[0].Detail, ";clamped=member.use_camera;") {
		t.Errorf("setup_chosen rows %+v, want one listing the clamped camera", chosen)
	}
	// Community's own change (create_private_channels off) and its cap;
	// the clamped camera cell is not a change.
	changed := auditRows(t, f.authFixture, store.AuditPermissionsChanged)
	if len(changed) != 1 || strings.Contains(changed[0].Detail, "use_camera") {
		t.Errorf("permissions_changed rows %+v, want one that leaves use_camera", changed)
	}
}

// TestPermissionsSetupPostWriteEffects: restricted on a pending server with
// connected people and an open member link has PUT /v1/permissions's
// effects: the link is suspended (invite_suspended), every human socket is
// owed conch.permissions_changed.v1 and the directory signal, and a member's
// directory narrows to the people they may know.
func TestPermissionsSetupPostWriteEffects(t *testing.T) {
	f := newHideFixture(t)
	ctx := context.Background()
	if _, err := f.srv.store.SetMayInvite(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.bob.ID, true); err != nil {
		t.Fatal(err)
	}
	appointForLegacyInvite(t, f.srv.store, f.bob.ID, f.chB.Name) // a private channel (issue #3213)
	inv, err := f.srv.store.CreateInvite(ctx, fmt.Sprintf("principal:%d", f.bob.ID), f.bob.ID,
		schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{f.chB.Name}}, store.InviteOptions{}, time.Now())
	if err != nil {
		t.Fatalf("bob makes a member link: %v", err)
	}
	_, before := f.list(t, f.bobTok, "")
	if !slices.Contains(f.among(listedIDs(before)), f.zed.ID) {
		t.Fatalf("before: bob's directory %v does not list zed", listedIDs(before))
	}
	viewers := f.subscribe(map[string]store.Principal{"root": f.root, "bob": f.bob, "zed": f.zed, "agent": f.agentA})
	for _, sub := range viewers {
		sub.takePermissions()
		sub.takeDirectory()
	}

	rec := f.do(t, http.MethodPut, "/v1/permissions/setup", f.rootTok, setupBody(t, schema.SetupChoiceRestricted, 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("restricted = %d %s", rec.Code, rec.Body)
	}

	rows := auditRows(t, f.authFixture, store.AuditInviteSuspended)
	if len(rows) != 1 || rows[0].Subject != fmt.Sprintf("invite:%d", inv.Invite.ID) {
		t.Errorf("invite_suspended rows %+v, want one for bob's link", rows)
	}
	for name, sub := range viewers {
		human := name != "agent"
		if got := sub.takePermissions(); got != human {
			t.Errorf("%s owed permissions_changed = %v, want %v", name, got, human)
		}
	}
	if got := viewers.owed(); !slices.Contains(got, "bob") || !slices.Contains(got, "zed") {
		t.Errorf("directory signal owed to %v, want bob and zed among them", got)
	}
	_, after := f.list(t, f.bobTok, "")
	if ids := f.among(listedIDs(after)); slices.Contains(ids, f.zed.ID) || slices.Contains(ids, f.carol.ID) {
		t.Errorf("after: bob's directory %v still lists people bob does not share a channel with", ids)
	}
}

// TestPermissionsWriteOutlivesTheRequest: a client that drops the connection
// once the write committed (the request's context cancelled between the
// commit and the answer) still gets the write's effects: everyone human is
// owed permissions_changed and bob's directory narrows. Both routes that
// write the document answer through answerPermissionsWrite.
func TestPermissionsWriteOutlivesTheRequest(t *testing.T) {
	for _, tt := range []struct {
		name, path string
		body       any
	}{
		{"setup restricted", "/v1/permissions/setup", schema.PermissionsSetupRequestV1{Choice: schema.SetupChoiceRestricted, Revision: 1}},
		{"preset personal", "/v1/permissions", schema.PutPermissionsRequestV1{Revision: 1, Preset: schema.PresetPersonal}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newHideFixture(t)
			viewers := f.subscribe(map[string]store.Principal{"root": f.root, "bob": f.bob})
			for _, sub := range viewers {
				sub.takePermissions()
				sub.takeDirectory()
			}
			body, err := json.Marshal(tt.body)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.srv.afterPermissionsCommit = cancel
			req := httptest.NewRequestWithContext(ctx, http.MethodPut, tt.path, strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer "+f.rootTok)
			rec := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(rec, req)
			f.srv.afterPermissionsCommit = nil
			if ctx.Err() == nil {
				t.Fatal("the hook did not run: the write was not committed")
			}
			if rec.Code != http.StatusOK {
				t.Errorf("answer = %d %s, want 200 built after the cancel", rec.Code, rec.Body)
			}
			for name, sub := range viewers {
				if !sub.takePermissions() {
					t.Errorf("%s was not owed permissions_changed", name)
				}
			}
			if got := viewers.owed(); !slices.Contains(got, "bob") {
				t.Errorf("directory signal owed to %v, want bob among them", got)
			}
		})
	}
}
