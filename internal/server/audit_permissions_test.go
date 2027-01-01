package server

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// auditActionPattern is what an audit action looks like: lower case words
// joined by "_" (and "message.post"'s dot). A constant whose value is not one
// (a SQL fragment named audit…SQL) is not an action.
var auditActionPattern = regexp.MustCompile(`^[a-z][a-z0-9_.]*$`)

// auditWriters is the functions that write an audit row and the position of
// their action parameter. writtenAuditActions adds every function that passes
// its own parameter named action on to one of these.
var auditWriters = map[string]int{
	"appendAuditEventTx": 3, // (ctx, tx, actor, action, …)
	"AppendAuditEvent":   2, // (ctx, actor, action, …)
	"AppendAuditEventAt": 2,
}

// writtenAuditActions reads the server's, the store's and the schema
// package's non-test source and returns every audit action it can see, with
// where it saw it:
//   - each string constant of the server and the store whose name starts
//     with Audit or audit, and each schema constant whose name starts with
//     AuditAction, whose value looks like an action;
//   - each string literal passed as the action of an audit write: to a
//     writer above, to a function that passes its action parameter on to
//     one, or as the action field of an auditRow;
//   - each string literal assigned to a variable named action.
//
// A constant passed as an action is one of the first kind. What it cannot see
// is an action built at run time, which no code here does.
func writtenAuditActions(t *testing.T) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	var files []*ast.File
	// Every package under internal/server, recursively, and pkg/schema.
	var paths []string
	if err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			paths = append(paths, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	schemaPaths, err := filepath.Glob(filepath.Join("..", "..", "pkg", "schema", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range schemaPaths {
		if !strings.HasSuffix(path, "_test.go") {
			paths = append(paths, path)
		}
	}
	for _, path := range paths {
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	if len(files) < 100 {
		t.Fatalf("read only %d source files", len(files))
	}
	found := map[string]string{}
	add := func(v string, pos token.Pos) {
		if _, seen := found[v]; !seen {
			found[v] = fset.Position(pos).String()
		}
	}
	literal := func(e ast.Expr) (string, bool) {
		bl, ok := e.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(bl.Value)
		return v, err == nil
	}

	// Constants.
	for _, f := range files {
		schemaFile := f.Name.Name == "schema"
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					named := strings.HasPrefix(n.Name, "Audit") || strings.HasPrefix(n.Name, "audit")
					if schemaFile {
						named = strings.HasPrefix(n.Name, "AuditAction")
					}
					if v, ok := literal(vs.Values[i]); ok && named && auditActionPattern.MatchString(v) {
						add(v, n.Pos())
					}
				}
			}
		}
	}

	// Functions that pass their action parameter on to a writer, to a fixed
	// point.
	writers := maps.Clone(auditWriters)
	for changed := true; changed; {
		changed = false
		for _, f := range files {
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				if _, known := writers[fn.Name.Name]; known {
					continue
				}
				at := -1
				i := 0
				for _, field := range fn.Type.Params.List {
					for _, n := range field.Names {
						if n.Name == "action" {
							at = i
						}
						i++
					}
				}
				if at < 0 {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if idx, ok := writers[callName(call)]; ok && idx < len(call.Args) {
						if id, ok := call.Args[idx].(*ast.Ident); ok && id.Name == "action" {
							writers[fn.Name.Name] = at
							changed = true
						}
					}
					return true
				})
			}
		}
	}

	// Literals at the writes, and in action variables.
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if idx, ok := writers[callName(x)]; ok && idx < len(x.Args) {
					if v, ok := literal(x.Args[idx]); ok {
						add(v, x.Args[idx].Pos())
					}
				}
			case *ast.CompositeLit:
				if id, ok := x.Type.(*ast.Ident); ok && id.Name == "auditRow" {
					for _, el := range x.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "action" {
								if v, ok := literal(kv.Value); ok {
									add(v, kv.Value.Pos())
								}
							}
						}
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == "action" && i < len(x.Rhs) {
						if v, ok := literal(x.Rhs[i]); ok && v != "" {
							add(v, x.Rhs[i].Pos())
						}
					}
				}
			}
			return true
		})
	}
	return found
}

func callName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}

// TestPermissionAuditCategoriesCoverEveryAction is the structural test of
// the permission audit view (issue #3253): every audit action the code writes
// is in a category or in notPermissionAuditActions, never both and never
// twice, and every action the table names is one the code writes, so a typo
// in the table is caught too. A new action fails here until someone decides
// where it belongs.
func TestPermissionAuditCategoriesCoverEveryAction(t *testing.T) {
	written := writtenAuditActions(t)
	for _, probe := range []string{"channel_created", "invite_created", "manifest_created", "message.post", "setup_chosen", "credential_created", "notify_sent", AuditPermissionAuditViewed} {
		if _, ok := written[probe]; !ok {
			t.Fatalf("the source scan did not find %q: it no longer sees what the code writes", probe)
		}
	}
	placed := map[string]string{}
	place := func(action, where string) {
		if prev, ok := placed[action]; ok {
			t.Errorf("%q is in %s and in %s", action, prev, where)
			return
		}
		placed[action] = where
	}
	for _, c := range schema.Vocabularies["PermissionAuditCategory"] {
		def := permissionAuditCategories[schema.PermissionAuditCategory(c)]
		for _, a := range def.actions {
			place(a, "category "+c)
		}
		for _, a := range def.memberLinkActions {
			place(a, "category "+c+" (member-made)")
		}
	}
	for _, a := range notPermissionAuditActions {
		place(a, "notPermissionAuditActions")
	}
	var missing []string
	for a, pos := range written {
		if _, ok := placed[a]; !ok {
			missing = append(missing, a+" ("+pos+")")
		}
	}
	slices.Sort(missing)
	for _, m := range missing {
		t.Errorf("audit action %s is in no permission audit category and not in notPermissionAuditActions", m)
	}
	for a, where := range placed {
		if _, ok := written[a]; !ok {
			t.Errorf("%s names %q, which no code writes", where, a)
		}
	}
}

// Every category of the vocabulary has a row in the table, all included,
// which is computed; the table has no other.
func TestPermissionAuditCategoryTable(t *testing.T) {
	for _, c := range schema.Vocabularies["PermissionAuditCategory"] {
		cat := schema.PermissionAuditCategory(c)
		if _, ok := permissionAuditSelection(cat); !ok {
			t.Errorf("category %q selects nothing", c)
		}
		_, inTable := permissionAuditCategories[cat]
		if inTable == (cat == schema.PermissionAuditAll) {
			t.Errorf("category %q in the table = %t", c, inTable)
		}
	}
	if len(permissionAuditCategories) != len(schema.Vocabularies["PermissionAuditCategory"])-1 {
		t.Errorf("the table has %d categories", len(permissionAuditCategories))
	}
	if _, ok := permissionAuditSelection("nope"); ok {
		t.Error("an unknown category selects something")
	}
	all, _ := permissionAuditSelection(schema.PermissionAuditAll)
	for c, def := range permissionAuditCategories {
		for _, a := range def.actions {
			if !slices.Contains(all.actions, a) {
				t.Errorf("all is missing %q of %s", a, c)
			}
		}
		for _, a := range def.memberLinkActions {
			if !slices.Contains(all.memberLinkActions, a) {
				t.Errorf("all is missing member-made %q of %s", a, c)
			}
		}
	}
	rooms := slices.Clone(permissionAuditCategories[schema.PermissionAuditTemporaryRooms].actions)
	slices.Sort(rooms)
	if want := []string{"temporary_room_access_changed", "temporary_room_closed", "temporary_room_created", "temporary_room_owner_changed",
		"temporary_room_purged", "temporary_room_read", "temporary_room_settings_changed"}; !slices.Equal(rooms, want) {
		t.Errorf("temporary_rooms holds %q, want %q", rooms, want)
	}
	// Whatever a later issue adds: a temporary_room_ action is in this
	// category and in no other place.
	for a, pos := range writtenAuditActions(t) {
		if strings.HasPrefix(a, "temporary_room_") && !slices.Contains(rooms, a) {
			t.Errorf("%s (%s) is not in the temporary_rooms category", a, pos)
		}
	}
}

// permissionAuditPage reads one page as token and fails the test unless it
// is a 200 whose body is a valid conch PermissionAuditPageV1.
func permissionAuditPage(t *testing.T, f *authFixture, token, query string) schema.PermissionAuditPageV1 {
	t.Helper()
	rec := f.do(t, "GET", "/v1/audit/permissions"+query, token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/audit/permissions%s = %d %s", query, rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	dec := json.NewDecoder(rec.Body)
	dec.DisallowUnknownFields()
	var page schema.PermissionAuditPageV1
	if err := dec.Decode(&page); err != nil {
		t.Fatal(err)
	}
	if page.Events == nil {
		t.Fatal("events = null, want []")
	}
	if err := page.Validate(); err != nil {
		t.Fatal(err)
	}
	return page
}

// The guard is the export's: read_audit_log, re-read on every request; a
// proof from a non-owner's browser session; agents refused on the route
// itself, with or without the grant; nobody unauthenticated.
func TestPermissionAuditGuard(t *testing.T) {
	ctx := context.Background()
	f := newRestrictedFixture(t, Config{})
	session := func(id int64) string {
		t.Helper()
		_, tok, err := f.srv.store.CreateRenewableCredential(ctx, "system", id, "browser", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	opSession, ownerSession := session(f.op.ID), session(f.root.ID)
	// Acting as a member: a credential of the member that an operator made.
	_, actAsTok, err := f.srv.store.CreateCredential(ctx, principalActorOf(f.op.ID), f.member.ID, "act as", nil)
	if err != nil {
		t.Fatal(err)
	}
	member := strconv.FormatInt(f.member.ID, 10)
	type want struct {
		status int
		code   string
	}
	tests := []struct {
		name  string
		token string
		// cell is the operator column's read_audit_log when the request is sent.
		cell bool
		want want
		// previewAs, when set, is sent as the preview header.
		previewAs string
	}{
		{"owner", f.rootTok, false, want{http.StatusOK, ""}, ""},
		{"owner's browser session without a proof", ownerSession, false, want{http.StatusOK, ""}, ""},
		{"operator without read_audit_log", f.opTok, false, want{http.StatusForbidden, schema.ErrorCodePermissionDenied}, ""},
		{"member", f.memberTok, false, want{http.StatusForbidden, "forbidden"}, ""},
		{"agent without the grant", f.agTok, false, want{http.StatusForbidden, "forbidden"}, ""},
		{"unauthenticated", "", false, want{http.StatusUnauthorized, "unauthenticated"}, ""},
		{"garbage credential", "not-a-credential", false, want{http.StatusUnauthorized, "unauthenticated"}, ""},
		{"acting as a member", actAsTok, false, want{http.StatusForbidden, "forbidden"}, ""},
		{"owner previewing a member", f.rootTok, false, want{http.StatusForbidden, schema.ErrorCodePreviewReadOnly}, member},
		{"operator with read_audit_log", f.opTok, true, want{http.StatusOK, ""}, ""},
		{"operator's browser session without a proof", opSession, true, want{http.StatusForbidden, schema.ErrorCodeReauthRequired}, ""},
		{"member, the operator cell on", f.memberTok, true, want{http.StatusForbidden, "forbidden"}, ""},
		// Taken away again: the next request is refused.
		{"operator, read_audit_log taken away", f.opTok, false, want{http.StatusForbidden, schema.ErrorCodePermissionDenied}, ""},
	}
	cell := false
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.cell != cell {
				f.setOperatorCells(t, tt.cell, schema.PermReadAuditLog)
				cell = tt.cell
			}
			before := len(f.audit(t))
			req := httptest.NewRequest("GET", "/v1/audit/permissions", nil)
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			if tt.previewAs != "" {
				req.Header.Set(previewHeader, tt.previewAs)
			}
			rec := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(rec, req)
			if rec.Code != tt.want.status {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, tt.want.status)
			}
			if tt.want.status != http.StatusOK {
				if code := decodeBody[schema.Error](t, rec).Code; code != tt.want.code {
					t.Errorf("code = %q, want %q", code, tt.want.code)
				}
				if strings.Contains(rec.Body.String(), "conch.audit_event") {
					t.Errorf("a refused caller was sent audit rows: %s", rec.Body)
				}
				return
			}
			// A read writes its permission_audit_viewed row at most, and
			// no audit_exported.
			for _, e := range f.audit(t)[before:] {
				if e.Action != AuditPermissionAuditViewed {
					t.Errorf("a read wrote a %s row", e.Action)
				}
			}
			if after := len(f.audit(t)); after > before+1 {
				t.Errorf("a read wrote %d audit rows", after-before)
			}
		})
	}
}

// An agent whose manifest grants read_audit_log reads the trail through the
// admin door only (export_audit, and the view through read_permission_audit,
// TestAdminPermissionAuditDoor); the view, like the export, is refused to it
// on the route itself.
func TestPermissionAuditAgentWithTheGrant(t *testing.T) {
	f := newActAsFixture(t, schema.PermReadAuditLog)
	if got := f.exportAudit(t, f.agentTok); got != http.StatusOK {
		t.Fatalf("the agent's grant through the door = %d, want 200", got)
	}
	for _, path := range []string{"/v1/audit/permissions", "/v1/audit"} {
		rec := f.do(t, "GET", path, f.agentTok, "")
		assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
	}
}

// doorPermissionAudit submits read_permission_audit as tok with params and
// returns the door's result, which ran.
func doorPermissionAudit(t *testing.T, d *doorFixture, tok, params string) schema.AdminActionResultV1 {
	t.Helper()
	rec := d.do(t, "POST", "/v1/admin/actions", tok, submitBody(schema.AdminActionReadPermissionAudit, nil, params, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("read_permission_audit %s = %d %s", params, rec.Code, rec.Body)
	}
	res := decodeBody[schema.AdminActionResultV1](t, rec)
	if err := res.Validate(); err != nil || res.Status != schema.AdminActionRan {
		t.Fatalf("read_permission_audit result = %+v (%v), want a valid ran", res, err)
	}
	return res
}

// viewedRows is every permission_audit_viewed row, oldest first.
func viewedRows(t *testing.T, f *authFixture) []store.AuditEvent {
	t.Helper()
	var out []store.AuditEvent
	for _, e := range f.audit(t) {
		if e.Action == AuditPermissionAuditViewed {
			out = append(out, e)
		}
	}
	return out
}

// TestAdminPermissionAuditDoor (issue #3272): an AI administrator holding
// read_audit_log reads the permission audit view through the door's
// read_permission_audit, direct, and gets the page an owner reading the route
// gets; one without the grant is refused as on export_audit, before anything
// is dispatched or recorded; and the route judges the params, so a bad
// category, cursor or limit is its 400.
func TestAdminPermissionAuditDoor(t *testing.T) {
	t.Run("granted", func(t *testing.T) {
		d := newDoorFixture(t, schema.PermReadAuditLog)
		res := doorPermissionAudit(t, d, d.agentTok, `{"category":"agents","limit":5}`)
		if res.HTTPStatus != http.StatusOK {
			t.Fatalf("the route answered %d %s through the door, want 200", res.HTTPStatus, res.Result)
		}
		dec := json.NewDecoder(strings.NewReader(string(res.Result)))
		dec.DisallowUnknownFields()
		var got schema.PermissionAuditPageV1
		if err := dec.Decode(&got); err != nil {
			t.Fatalf("the door's result is not a page: %v (%s)", err, res.Result)
		}
		want := permissionAuditPage(t, d.authFixture, d.rootTok, "?category=agents&limit=5")
		if len(got.Events) == 0 {
			t.Fatal("the agents category is empty; the fixture wrote the agent's manifest")
		}
		if gb, _ := json.Marshal(got); string(gb) != string(mustJSON(t, want)) {
			t.Errorf("through the door:\n%s\nthe owner on the route:\n%s", gb, mustJSON(t, want))
		}
		// The route itself still refuses the agent.
		assertErrorBody(t, d.do(t, "GET", "/v1/audit/permissions?category=agents", d.agentTok, ""), http.StatusForbidden, "forbidden")
	})
	t.Run("not granted", func(t *testing.T) {
		d := newDoorFixture(t, schema.PermManageMembers)
		before := len(viewedRows(t, d.authFixture))
		rec := d.do(t, "POST", "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionReadPermissionAudit, nil, `{"category":"agents"}`, ""))
		assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodePermissionDenied)
		if e := decodeBody[schema.Error](t, rec); e.Permission != schema.PermReadAuditLog {
			t.Errorf("refusal names %q, want read_audit_log", e.Permission)
		}
		if after := len(viewedRows(t, d.authFixture)); after != before {
			t.Errorf("a refused submit wrote %d permission_audit_viewed rows", after-before)
		}
	})
	t.Run("bad params", func(t *testing.T) {
		d := newDoorFixture(t, schema.PermReadAuditLog)
		// The route's 400, carried in the door's result.
		for _, params := range []string{
			`{"category":"nope"}`, `{"category":"ALL"}`, `{"category":""}`,
			`{"before":0}`, `{"before":-3}`, `{"before":"x"}`, `{"before":1.5}`,
			`{"limit":0}`, `{"limit":201}`, `{"limit":1.5}`, `{"limit":"abc"}`, `{"limit":true}`,
		} {
			t.Run(params, func(t *testing.T) {
				before := len(viewedRows(t, d.authFixture))
				res := doorPermissionAudit(t, d, d.agentTok, params)
				var e schema.Error
				if err := json.Unmarshal(res.Result, &e); err != nil || res.HTTPStatus != http.StatusBadRequest || e.Code != "invalid_request" {
					t.Errorf("the route answered %d %s, want 400 invalid_request", res.HTTPStatus, res.Result)
				}
				if after := len(viewedRows(t, d.authFixture)); after != before {
					t.Errorf("a refused read wrote %d permission_audit_viewed rows", after-before)
				}
			})
		}
		// What the door itself refuses: a param the route does not take,
		// and params that are not an object.
		for _, params := range []string{`{"after":1}`, `{"category":"agents","cursor":2}`, `["agents"]`, `{"limit":null}`} {
			t.Run(params, func(t *testing.T) {
				rec := d.do(t, "POST", "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionReadPermissionAudit, nil, params, ""))
				assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
			})
		}
	})
}

// TestAdminPermissionAuditDoorViewedRow (issue #3272): a read through the
// door writes permission_audit_viewed exactly as an owner's read of the route
// does, under the same ten-minute throttle per credential and category, with
// the same detail; the agent's row names the agent as actor and its sponsor
// (#3149), the owner's names no sponsor.
func TestAdminPermissionAuditDoorViewedRow(t *testing.T) {
	steps := []struct {
		name    string
		params  string
		advance time.Duration
		wantNew bool
		detail  string
	}{
		{"the first read", `{"category":"agents"}`, 0, true, "category=agents before=0 limit=50"},
		{"the same category again", `{"category":"agents"}`, 0, false, ""},
		{"another page", `{"category":"agents","before":1000000,"limit":10}`, 0, false, ""},
		{"another category", `{"category":"brakes","limit":7}`, 0, true, "category=brakes before=0 limit=7"},
		{"the default category is all", ``, 0, true, "category=all before=0 limit=50"},
		{"all by name", `{"category":"all"}`, 0, false, ""},
		{"still inside the window", `{"category":"agents"}`, 9 * time.Minute, false, ""},
		{"the window over", `{"category":"agents"}`, time.Minute, true, "category=agents before=0 limit=50"},
	}
	for _, reader := range []string{"an owner on the route", "an AI administrator through the door"} {
		t.Run(reader, func(t *testing.T) {
			ctx := context.Background()
			d := newDoorFixture(t, schema.PermReadAuditLog)
			var mu sync.Mutex
			clock := time.Now()
			d.srv.now = func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return clock
			}
			agentDoor := reader != "an owner on the route"
			wantActor, wantSponsor := principalActorOf(d.root.ID), ""
			if agentDoor {
				sponsor, found, err := d.srv.store.AgentSponsor(ctx, d.agent.ID)
				if err != nil || !found {
					t.Fatalf("the agent's sponsor: %d, %t, %v", sponsor, found, err)
				}
				wantActor, wantSponsor = principalActorOf(d.agent.ID), principalActorOf(sponsor)
			}
			for _, st := range steps {
				mu.Lock()
				clock = clock.Add(st.advance)
				mu.Unlock()
				before := len(viewedRows(t, d.authFixture))
				if agentDoor {
					if res := doorPermissionAudit(t, d, d.agentTok, st.params); res.HTTPStatus != http.StatusOK {
						t.Fatalf("%s: the route answered %d %s", st.name, res.HTTPStatus, res.Result)
					}
				} else {
					permissionAuditPage(t, d.authFixture, d.rootTok, queryOf(t, st.params))
				}
				rows := viewedRows(t, d.authFixture)
				if got := len(rows) > before; got != st.wantNew {
					t.Fatalf("%s: wrote a row = %t, want %t", st.name, got, st.wantNew)
				}
				if !st.wantNew {
					continue
				}
				last := rows[len(rows)-1]
				if len(rows) != before+1 || last.Actor != wantActor || last.Sponsor != wantSponsor || last.Subject != "audit:permissions" || last.Detail != st.detail {
					t.Errorf("%s: %d new rows, last %+v; want one by %s sponsored by %q, detail %q", st.name, len(rows)-before, last, wantActor, wantSponsor, st.detail)
				}
			}
		})
	}
}

// queryOf is read_permission_audit's params as the route's query, as the
// door's builder sends them.
func queryOf(t *testing.T, params string) string {
	t.Helper()
	if params == "" {
		return ""
	}
	entry := adminCatalogByAction[schema.AdminActionReadPermissionAudit]
	ctx := context.WithValue(context.Background(), adminBuildingKey{}, entry)
	req, _, refusal := entry.build(ctx, nil, adminBuildInput{params: json.RawMessage(params)})
	if refusal != nil {
		t.Fatalf("params %s refused: %+v", params, refusal)
	}
	if req.query == "" {
		return ""
	}
	return "?" + req.query
}

func TestPermissionAuditBadQuery(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	for _, q := range []string{
		"?limit=0", "?limit=-1", "?limit=201", "?limit=abc", "?limit=", "?limit=%2B1", "?limit=1.5", "?limit=1&limit=2",
		"?before=0", "?before=-3", "?before=x", "?before=", "?before=%2B5", "?before=99999999999999999999", "?before=1&before=2",
		"?category=", "?category=nope", "?category=ALL", "?category=all&category=agents",
		"?limit=%zz",
	} {
		t.Run(q, func(t *testing.T) {
			before := len(f.audit(t))
			rec := f.do(t, "GET", "/v1/audit/permissions"+q, f.rootTok, "")
			assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
			if after := len(f.audit(t)); after != before {
				t.Errorf("a refused read wrote %d audit rows", after-before)
			}
		})
	}
	for _, q := range []string{"?limit=1", "?limit=200", "?before=1", "?category=all&limit=50&before=9223372036854775807"} {
		permissionAuditPage(t, f, f.rootTok, q)
	}
}

// Pages go down by id, a category holds its own actions and no others, the
// cursor works to the end, and an empty page is [] with no cursor.
func TestPermissionAuditPaging(t *testing.T) {
	ctx := context.Background()
	f := newAuthFixture(t, AuthRequired)
	byCategory := map[schema.PermissionAuditCategory][]int64{}
	var noise []int64
	appendRow := func(action string) int64 {
		t.Helper()
		e, err := f.srv.store.AppendAuditEvent(ctx, "system", action, "server", "")
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	for round := 0; round < 3; round++ {
		for _, c := range []schema.PermissionAuditCategory{
			schema.PermissionAuditPermissions, schema.PermissionAuditBrakes, schema.PermissionAuditAgents,
			schema.PermissionAuditOperatorStanding,
		} {
			for _, a := range permissionAuditCategories[c].actions {
				byCategory[c] = append(byCategory[c], appendRow(a))
			}
		}
		noise = append(noise, appendRow("message.post"), appendRow(store.AuditChannelCreated))
	}
	var all []int64
	for _, ids := range byCategory {
		all = append(all, ids...)
	}
	byCategory[schema.PermissionAuditAll] = all
	firstSeeded := slices.Min(all)
	for c, ids := range byCategory {
		// The rows a category holds, newest first. Rows the fixture made
		// before the seeding may be on a page too (the document's first
		// write), so the pages are compared on the seeded ids alone.
		want := slices.Clone(ids)
		slices.Sort(want)
		slices.Reverse(want)
		t.Run(string(c), func(t *testing.T) {
			var got []int64
			before := ""
			for n := 0; ; n++ {
				if n > 100 {
					t.Fatal("the pages do not end")
				}
				page := permissionAuditPage(t, f, f.rootTok, "?category="+string(c)+"&limit=4"+before)
				if page.Category != c {
					t.Errorf("category = %q, want %q", page.Category, c)
				}
				if len(page.Events) > 4 {
					t.Fatalf("a page of %d rows, limit 4", len(page.Events))
				}
				if page.Activity == nil {
					t.Error("a page without activity")
				}
				for _, e := range page.Events {
					got = append(got, e.ID)
				}
				if page.NextBefore == 0 {
					break
				}
				before = "&before=" + strconv.FormatInt(page.NextBefore, 10)
			}
			seeded := slices.DeleteFunc(slices.Clone(got), func(id int64) bool { return id < firstSeeded })
			if !slices.Equal(seeded, want) {
				t.Errorf("ids = %v, want %v", seeded, want)
			}
			for _, id := range noise {
				if slices.Contains(got, id) {
					t.Errorf("row %d (not a permission event) is on the %s pages", id, c)
				}
			}
		})
	}

	empty := f.do(t, "GET", "/v1/audit/permissions?category=temporary_rooms&before="+strconv.FormatInt(firstSeeded, 10), f.rootTok, "")
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), `"events":[]`) || strings.Contains(empty.Body.String(), "next_before") {
		t.Errorf("the empty category = %d %s, want events [] and no next_before", empty.Code, empty.Body)
	}
	last := permissionAuditPage(t, f, f.rootTok, "?limit=1&before=1")
	if len(last.Events) != 0 || last.NextBefore != 0 {
		t.Errorf("below the first id: %+v, want an empty page", last)
	}
	// A full last page sends no cursor when nothing is below it.
	exact := permissionAuditPage(t, f, f.rootTok, "?category=brakes&limit="+strconv.Itoa(len(byCategory[schema.PermissionAuditBrakes])))
	if exact.NextBefore != 0 {
		t.Errorf("a page holding every row has next_before %d", exact.NextBefore)
	}
}

// member_links holds the rows of links members made, closed by whoever,
// and not an operator's or an owner's links.
func TestPermissionAuditMemberLinks(t *testing.T) {
	f := newInviteFixture(t, Config{})
	c := f.linkCallers(t)
	memberLink := f.createMemberLink(t, c.member, schema.CreateInviteRequestV2{Kind: schema.InviteKindMember})
	ownerLink := f.createMemberLink(t, f.rootTok, schema.CreateInviteRequestV2{Kind: schema.InviteKindMember})
	for _, id := range []int64{memberLink.Invite.ID, ownerLink.Invite.ID} {
		if rec := f.send(t, "DELETE", "/v1/invites/"+strconv.FormatInt(id, 10), f.rootTok, "", ""); rec.Code/100 != 2 {
			t.Fatalf("close invite %d = %d %s", id, rec.Code, rec.Body)
		}
	}
	mine := "invite:" + strconv.FormatInt(memberLink.Invite.ID, 10)
	theirs := "invite:" + strconv.FormatInt(ownerLink.Invite.ID, 10)
	for _, cat := range []string{"member_links", "all"} {
		page := permissionAuditPage(t, f.authFixture, f.rootTok, "?category="+cat)
		var got []string
		for _, e := range page.Events {
			if e.Subject == theirs {
				t.Errorf("%s: the owner's link is listed: %s", cat, e.Action)
			}
			if e.Subject == mine {
				got = append(got, e.Action)
			}
		}
		if want := []string{store.AuditInviteClosed, store.AuditInviteCreated}; !slices.Equal(got, want) {
			t.Errorf("%s: the member's link rows = %v, want %v", cat, got, want)
		}
	}
	// The owner's link is still in the export: the view narrows, it hides
	// nothing from a holder of read_audit_log.
	if body := f.do(t, "GET", "/v1/audit", f.rootTok, "").Body.String(); !strings.Contains(body, `"subject":"`+theirs+`"`) {
		t.Error("the export lost the owner's link")
	}
}

// member_channels_created_7d counts channel_created rows by members over the
// seven days to the server's clock: the row exactly seven days old is out.
func TestPermissionAuditActivity(t *testing.T) {
	ctx := context.Background()
	f := newInviteFixture(t, Config{})
	now := f.srv.now()
	weekAgo := now.Add(-time.Duration(schema.PermissionAuditActivityWindowSeconds) * time.Second)
	for _, r := range []struct {
		actor string
		at    time.Time
	}{
		{principalActorOf(f.alice.ID), weekAgo},
		{principalActorOf(f.alice.ID), weekAgo.Add(time.Millisecond)},
		{principalActorOf(f.alice.ID), now},
		{principalActorOf(f.root.ID), now},
	} {
		if _, err := f.srv.store.AppendAuditEventAt(ctx, r.actor, store.AuditChannelCreated, "channel:1", "", r.at); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int64 {
		t.Helper()
		page := permissionAuditPage(t, f.authFixture, f.rootTok, "?category=temporary_rooms")
		if page.Activity == nil {
			t.Fatal("no activity")
		}
		return page.Activity.MemberChannelsCreated7d
	}
	if got := count(); got != 2 {
		t.Errorf("member_channels_created_7d = %d, want 2", got)
	}
	f.advance(time.Millisecond)
	if got := count(); got != 1 {
		t.Errorf("a millisecond later = %d, want 1", got)
	}
	f.advance(7 * 24 * time.Hour)
	if got := count(); got != 0 {
		t.Errorf("a week later = %d, want 0", got)
	}
}

func principalActorOf(id int64) string { return "principal:" + strconv.FormatInt(id, 10) }

// A read is recorded once per credential and category in ten minutes,
// whatever the cursor: paging is one row, another category or another
// sign-in is another, and the window's end lets the next read write again.
func TestPermissionAuditViewedRow(t *testing.T) {
	ctx := context.Background()
	f := newInviteFixture(t, Config{})
	_, secondTok, err := f.srv.store.CreateCredential(ctx, "system", f.root.ID, "second", nil)
	if err != nil {
		t.Fatal(err)
	}
	viewed := func() []store.AuditEvent {
		t.Helper()
		var out []store.AuditEvent
		for _, e := range f.audit(t) {
			if e.Action == AuditPermissionAuditViewed {
				out = append(out, e)
			}
		}
		return out
	}
	steps := []struct {
		name    string
		token   string
		query   string
		advance time.Duration
		wantNew bool
	}{
		{"the first read", f.rootTok, "?category=agents", 0, true},
		{"the same category again", f.rootTok, "?category=agents", 0, false},
		{"another page, a cursor at the top", f.rootTok, "?category=agents&before=9223372036854775807&limit=10", 0, false},
		{"another category", f.rootTok, "?category=brakes", 0, true},
		{"the default category is all", f.rootTok, "", 0, true},
		{"all by name", f.rootTok, "?category=all", 0, false},
		{"another credential", secondTok, "?category=agents", 0, true},
		{"still inside the window", f.rootTok, "?category=agents", 9 * time.Minute, false},
		{"the window over", f.rootTok, "?category=agents", time.Minute, true},
	}
	for _, st := range steps {
		f.advance(st.advance)
		before := len(viewed())
		permissionAuditPage(t, f.authFixture, st.token, st.query)
		rows := viewed()
		if got := len(rows) > before; got != st.wantNew {
			t.Fatalf("%s: wrote a row = %t, want %t", st.name, got, st.wantNew)
		}
		if st.wantNew {
			if last := rows[len(rows)-1]; last.Actor != principalActorOf(f.root.ID) || last.Subject != "audit:permissions" || !strings.HasPrefix(last.Detail, "category=") {
				t.Errorf("%s: row = %+v", st.name, last)
			}
		}
	}
	if got := viewed()[0].Detail; got != "category=agents before=0 limit=50" {
		t.Errorf("the first row's detail = %q", got)
	}
	// Concurrent first reads of one category write one row.
	before := len(viewed())
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rec := f.do(t, "GET", "/v1/audit/permissions?category=permissions", f.rootTok, ""); rec.Code != http.StatusOK {
				t.Errorf("concurrent read = %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if got := len(viewed()) - before; got != 1 {
		t.Errorf("8 concurrent reads wrote %d rows, want 1", got)
	}
}
