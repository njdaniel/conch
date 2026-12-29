package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The limits block (Permissions V2 B6, issue #3156) through the routes: the
// document answers it, the PUT lowers, clears and refuses above the ceiling,
// each limit binds the act it names, and the admin door carries it through
// the existing approval.

// TestLimitReadsGoThroughTheirFunction pins 04-multi-community.md §6 rule 3:
// a host flag or compiled bound of a limit is read in its one function, and
// nowhere else, so multi-community P2 changes those functions and not their
// callers. It fails on a direct read of createsPerDay (removed),
// defaultCreatePerPrincipal or Config.InviteAllowance outside it, and on a
// read of the store's compiled bounds or permission_limits outside
// store/limits.go.
func TestLimitReadsGoThroughTheirFunction(t *testing.T) {
	type rule struct {
		ident string
		// allowed is the top-level declarations ("file decl") that may name
		// ident; any other is a direct read.
		allowed []string
		// selector says ident is matched as a field or package selector
		// (x.ident); otherwise as a bare identifier.
		selector bool
	}
	rules := []rule{
		{ident: "createsPerDay"},
		{ident: "defaultCreatePerPrincipal", allowed: []string{"invite_limits.go defaultCreatePerPrincipal", "invite_limits.go defaultInviteLimits"}},
		{ident: "InviteAllowance", selector: true, allowed: []string{"limits.go limitCeilings"}},
		{ident: "DefaultMemberLinksPerHour", selector: true, allowed: []string{"invite_limits.go defaultCreatePerPrincipal"}},
		{ident: "DefaultChannelsPerDay", selector: true},
		{ident: "DefaultPersonalInviteAllowance", selector: true},
		{ident: "MemberLinksPerHour", selector: true, allowed: []string{"limits.go memberLinksPerHour"}},
		// The lifetime channel cap (#3157): its flag, its default.
		{ident: "ChannelsPerMember", selector: true, allowed: []string{"limits.go limitCeilings"}},
		{ident: "DefaultChannelsPerMember", selector: true},
		// The temporary-room quotas (#3233): their flags, their defaults.
		{ident: "TemporaryRoomsOwnedPerPerson", selector: true, allowed: []string{"limits.go limitCeilings"}},
		{ident: "TemporaryRoomCreationsPerHour", selector: true, allowed: []string{"limits.go limitCeilings"}},
		{ident: "TemporaryRoomsAtOnce", selector: true, allowed: []string{"limits.go limitCeilings"}},
		{ident: "TemporaryRoomMaxCapacity", selector: true, allowed: []string{"limits.go limitCeilings"}},
		{ident: "DefaultTemporaryRoomsOwnedPerPerson", selector: true},
		{ident: "DefaultTemporaryRoomCreationsPerHour", selector: true},
		{ident: "DefaultTemporaryRoomsAtOnce", selector: true},
		{ident: "DefaultTemporaryRoomMaxCapacity", selector: true},
	}
	storeRules := []rule{
		{ident: "DefaultPersonalInviteAllowance", allowed: []string{"limits.go *"}},
		{ident: "DefaultMemberLinksPerHour", allowed: []string{"limits.go *"}},
		{ident: "DefaultChannelsPerDay", allowed: []string{"limits.go *"}},
		{ident: "limitCompiled", allowed: []string{"limits.go *"}},
		{ident: "storedLimitTx", allowed: []string{"limits.go *"}},
		{ident: "effectiveLimitTx", allowed: []string{"limits.go *"}},
		{ident: "DefaultChannelsPerMember", allowed: []string{"limits.go *"}},
		{ident: "channelCapNoCapTx", allowed: []string{"limits.go *"}},
		{ident: "DefaultTemporaryRoomsOwnedPerPerson", selector: true, allowed: []string{"limits.go limitCompiled"}},
		{ident: "DefaultTemporaryRoomCreationsPerHour", selector: true, allowed: []string{"limits.go limitCompiled"}},
		{ident: "DefaultTemporaryRoomsAtOnce", selector: true, allowed: []string{"limits.go limitCompiled"}},
		{ident: "DefaultTemporaryRoomMaxCapacity", selector: true, allowed: []string{"limits.go limitCompiled"}},
		{ident: "temporaryRoomCeilingTx", selector: true, allowed: []string{"limits.go temporaryRoomsOwnedPerPersonTx", "limits.go temporaryRoomCreationsPerHourTx",
			"limits.go temporaryRoomsAtOnceTx", "limits.go temporaryRoomMaxCapacityTx"}},
	}
	check := func(dir string, rules []rule, sqlTable bool) {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			base := filepath.Base(path)
			// The identifiers that are a selector's field or package member.
			selIdents := map[*ast.Ident]bool{}
			ast.Inspect(file, func(n ast.Node) bool {
				if s, ok := n.(*ast.SelectorExpr); ok {
					selIdents[s.Sel] = true
				}
				return true
			})
			for _, decl := range file.Decls {
				names := declNames(decl)
				ast.Inspect(decl, func(n ast.Node) bool {
					var name string
					var sel bool
					switch n := n.(type) {
					case *ast.Ident:
						name, sel = n.Name, selIdents[n]
					case *ast.BasicLit:
						if sqlTable && base != "limits.go" && n.Kind == token.STRING && strings.Contains(n.Value, "permission_limits") &&
							n.Value != `"permission_limits"` { // the migration's name (store.go)
							t.Errorf("%s: names permission_limits outside store/limits.go", fset.Position(n.Pos()))
						}
						// D-B6-1's record is read in limits.go and written
						// by its migration alone.
						if sqlTable && base != "limits.go" && base != "channel_cap_migration.go" && n.Kind == token.STRING &&
							strings.Contains(n.Value, "permission_limit_no_cap") {
							t.Errorf("%s: names permission_limit_no_cap outside store/limits.go and its migration", fset.Position(n.Pos()))
						}
						return true
					default:
						return true
					}
					for _, r := range rules {
						if r.ident != name || r.selector != sel {
							continue
						}
						ok := false
						for _, d := range names {
							if slices.Contains(r.allowed, base+" "+d) || slices.Contains(r.allowed, base+" *") {
								ok = true
							}
						}
						if !ok {
							t.Errorf("%s: %s is read in %s %v; read it through its limit's one function", fset.Position(n.Pos()), r.ident, base, names)
						}
					}
					return true
				})
			}
		}
	}
	check(".", rules, true)
	check("store", storeRules, true)
}

// declNames is the names a top-level declaration declares: a func's name
// (with its receiver type, unqualified, dropped), or each const, var and
// type spec's names.
func declNames(decl ast.Decl) []string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		return []string{d.Name.Name}
	case *ast.GenDecl:
		var out []string
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.ValueSpec:
				for _, n := range s.Names {
					out = append(out, n.Name)
				}
			case *ast.TypeSpec:
				out = append(out, s.Name.Name)
			}
		}
		return out
	}
	return nil
}

// limitsFixture is the invite fixture with the host's allowance at 3 and
// alice free to make member links.
func newLimitsFixture(t *testing.T) *inviteFixture {
	t.Helper()
	f := newInviteFixture(t, Config{InviteAllowance: store.BoundOf(3)})
	if _, err := f.srv.store.SetMayInvite(context.Background(), fmt.Sprintf("principal:%d", f.root.ID), f.alice.ID, true); err != nil {
		t.Fatal(err)
	}
	return f
}

// putLimits sends PUT /v1/permissions with limits at the current revision,
// as tok.
func (f *inviteFixture) putLimits(t *testing.T, tok string, cs ...schema.PermissionLimitChangeV1) (int, schema.Error, schema.PermissionsResponseV1) {
	t.Helper()
	doc, err := f.srv.store.Permissions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(schema.PutPermissionsRequestV1{Revision: doc.Revision, Limits: cs})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.do(t, http.MethodPut, "/v1/permissions", tok, string(body))
	var e schema.Error
	var resp schema.PermissionsResponseV1
	if rec.Code == http.StatusOK {
		resp = decodeBody[schema.PermissionsResponseV1](t, rec)
	} else {
		e = decodeBody[schema.Error](t, rec)
	}
	return rec.Code, e, resp
}

func limitSet(l schema.PermissionLimit, v int64) schema.PermissionLimitChangeV1 {
	return schema.PermissionLimitChangeV1{Limit: l, Value: &v}
}

func limitClear(l schema.PermissionLimit) schema.PermissionLimitChangeV1 {
	return schema.PermissionLimitChangeV1{Limit: l, Clear: true}
}

// limitIs reports whether a block field is present and n.
func limitIs(p *int64, n int64) bool { return p != nil && *p == n }

func limitOf(t *testing.T, doc schema.PermissionsResponseV1, l schema.PermissionLimit) schema.PermissionLimitV1 {
	t.Helper()
	for _, v := range doc.Limits {
		if v.Limit == l {
			return v
		}
	}
	t.Fatalf("the document has no %s: %+v", l, doc.Limits)
	return schema.PermissionLimitV1{}
}

// aliceLinks makes member links as alice until one is refused, up to most,
// and reports how many were made and the refusal's status and code.
func (f *inviteFixture) aliceLinks(t *testing.T, most int) (int, int, string) {
	t.Helper()
	for n := 0; n <= most; n++ {
		rec := f.do(t, http.MethodPost, "/v2/invites", f.aliceTok, `{"kind":"member"}`)
		if rec.Code == http.StatusCreated {
			continue
		}
		return n, rec.Code, decodeBody[schema.Error](t, rec).Code
	}
	return most + 1, 0, ""
}

func TestPermissionsLimitsDocument(t *testing.T) {
	f := newLimitsFixture(t)
	rec := f.do(t, http.MethodGet, "/v1/permissions", f.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	doc := decodeBody[schema.PermissionsResponseV1](t, rec)
	if len(doc.Limits) != len(schema.PermissionLimits) {
		t.Fatalf("limits = %+v, want every limit", doc.Limits)
	}
	for _, tt := range []struct {
		limit schema.PermissionLimit
		want  int64
	}{
		// The host flag, the invite fixture's loose limiter burst, and the
		// compiled bound: what each limit was before the block.
		{schema.LimitMemberLinkAllowance, 3},
		{schema.LimitMemberLinksPerHour, 1_000_000},
		{schema.LimitChannelsPerDay, store.DefaultChannelsPerDay},
	} {
		v := limitOf(t, doc, tt.limit)
		if v.Value != nil || !limitIs(v.Default, tt.want) || !limitIs(v.Effective, tt.want) || !limitIs(v.Ceiling, tt.want) {
			t.Errorf("%s = %+v, want no value, and %d as default, effective and ceiling", tt.limit, v, tt.want)
		}
	}
	// The lifetime channel cap (#3157) on this new database: its default of
	// 10, and no ceiling, as the host sets no flag.
	if v := limitOf(t, doc, schema.LimitChannelsPerMember); v.Value != nil || !limitIs(v.Default, store.DefaultChannelsPerMember) ||
		!limitIs(v.Effective, store.DefaultChannelsPerMember) || v.Ceiling != nil {
		t.Errorf("channels_per_member = %+v, want the default 10 and no ceiling", v)
	}
	// An older client reads the same document and never sees the block:
	// every field it knew is as it was.
	var old map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &old); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"revision", "rows", "presets", "editable", "warnings", "updated_at"} {
		if _, ok := old[k]; !ok {
			t.Errorf("the answer lost %q", k)
		}
	}
}

func TestPermissionsLimitsWrite(t *testing.T) {
	f := newLimitsFixture(t)
	// Lowering binds at once.
	code, e, doc := f.putLimits(t, f.rootTok, limitSet(schema.LimitMemberLinkAllowance, 1))
	if code != http.StatusOK {
		t.Fatalf("lower = %d %+v", code, e)
	}
	if v := limitOf(t, doc, schema.LimitMemberLinkAllowance); !limitIs(v.Value, 1) || !limitIs(v.Effective, 1) {
		t.Errorf("after lowering, %+v", v)
	}
	if n, status, c := f.aliceLinks(t, 4); n != 1 || status != http.StatusForbidden || c != schema.ErrorCodeInviteAllowanceExceeded {
		t.Errorf("alice made %d links, then %d %s; want 1, then 403 invite_allowance_exceeded", n, status, c)
	}
	rec := f.do(t, http.MethodGet, "/v1/whoami", f.aliceTok, "")
	if who := decodeBody[schema.WhoAmIResponseV1](t, rec); who.InvitesRemaining == nil || *who.InvitesRemaining != 0 {
		t.Errorf("whoami invites_remaining = %v, want 0 under the lowered allowance", who.InvitesRemaining)
	}
	// Above the ceiling is refused, for the owner too, and writes nothing.
	before := doc.Revision
	code, e, _ = f.putLimits(t, f.rootTok, limitSet(schema.LimitMemberLinkAllowance, 4))
	if code != http.StatusConflict || e.Code != schema.ErrorCodeLimitAboveCeiling || !strings.Contains(e.Message, "at most 3") {
		t.Errorf("above the ceiling = %d %+v, want 409 limit_above_ceiling naming 3", code, e)
	}
	// Up to the ceiling is allowed; clearing reads the default again.
	if code, e, _ = f.putLimits(t, f.rootTok, limitSet(schema.LimitMemberLinkAllowance, 3)); code != http.StatusOK {
		t.Errorf("at the ceiling = %d %+v", code, e)
	}
	code, _, doc = f.putLimits(t, f.rootTok, limitClear(schema.LimitMemberLinkAllowance))
	if v := limitOf(t, doc, schema.LimitMemberLinkAllowance); code != http.StatusOK || v.Value != nil || !limitIs(v.Effective, 3) || doc.Revision != before+2 {
		t.Errorf("clear = %d %+v at revision %d, want the default at %d", code, v, doc.Revision, before+2)
	}
	// A member may not write the document.
	if code, e, _ = f.putLimits(t, f.aliceTok, limitSet(schema.LimitChannelsPerDay, 1)); code != http.StatusForbidden {
		t.Errorf("a member's write = %d %+v, want 403", code, e)
	}
	// A malformed limit is refused before anything is read.
	rec = f.do(t, http.MethodPut, "/v1/permissions", f.rootTok, `{"revision":9,"limits":[{"limit":"channels_per_day","value":-1}]}`)
	assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
}

// The temporary-room limits (issue #3233) are written as any other limit is:
// the write answers 200 with the new block, a mixed request writes both, a
// dry run writes nothing, a value above the host's flag is refused for the
// owner too, and an operator without change_server_settings is refused.
func TestPermissionsTemporaryRoomLimits(t *testing.T) {
	f := newInviteFixture(t, Config{InviteAllowance: store.BoundOf(3), TemporaryRoomsOwnedPerPerson: store.BoundOf(3), TemporaryRoomsAtOnce: store.BoundOf(5)})
	doc := decodeBody[schema.PermissionsResponseV1](t, f.do(t, http.MethodGet, "/v1/permissions", f.rootTok, ""))
	for _, want := range []struct {
		limit                       schema.PermissionLimit
		def, effective, hostCeiling int64
	}{
		{schema.LimitTemporaryRoomsOwnedPerPerson, 1, 1, 3},
		{schema.LimitTemporaryRoomCreationsPerHour, 6, 6, 6},
		{schema.LimitTemporaryRoomsAtOnce, 20, 5, 5},
		{schema.LimitTemporaryRoomMaxCapacity, 25, 25, 25},
	} {
		if v := limitOf(t, doc, want.limit); v.Value != nil || !limitIs(v.Default, want.def) || !limitIs(v.Effective, want.effective) || !limitIs(v.Ceiling, want.hostCeiling) {
			t.Errorf("%s = %+v, want default %d, effective %d, ceiling %d", want.limit, v, want.def, want.effective, want.hostCeiling)
		}
	}
	for _, tt := range []struct {
		name    string
		changes []schema.PermissionLimitChangeV1
		dry     bool
		status  int
		code    string
		limit   schema.PermissionLimit
		value   *int64
	}{
		{name: "set one", changes: []schema.PermissionLimitChangeV1{limitSet(schema.LimitTemporaryRoomsOwnedPerPerson, 2)}, status: 200, limit: schema.LimitTemporaryRoomsOwnedPerPerson, value: int64Ptr(2)},
		{name: "a dry run writes nothing", changes: []schema.PermissionLimitChangeV1{limitSet(schema.LimitTemporaryRoomsOwnedPerPerson, 3)}, dry: true, status: 200, limit: schema.LimitTemporaryRoomsOwnedPerPerson, value: int64Ptr(2)},
		{name: "above the flag", changes: []schema.PermissionLimitChangeV1{limitSet(schema.LimitTemporaryRoomsOwnedPerPerson, 4)}, status: 409, code: schema.ErrorCodeLimitAboveCeiling, limit: schema.LimitTemporaryRoomsOwnedPerPerson, value: int64Ptr(2)},
		{name: "mixed with an older limit", changes: []schema.PermissionLimitChangeV1{limitSet(schema.LimitMemberLinkAllowance, 1), limitSet(schema.LimitTemporaryRoomsAtOnce, 0)}, status: 200, limit: schema.LimitTemporaryRoomsAtOnce, value: int64Ptr(0)},
		{name: "clear", changes: []schema.PermissionLimitChangeV1{limitClear(schema.LimitTemporaryRoomsAtOnce)}, status: 200, limit: schema.LimitTemporaryRoomsAtOnce},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := decodeBody[schema.PermissionsResponseV1](t, f.do(t, http.MethodGet, "/v1/permissions", f.rootTok, ""))
			body, err := json.Marshal(schema.PutPermissionsRequestV1{Revision: now.Revision, Limits: tt.changes})
			if err != nil {
				t.Fatal(err)
			}
			path := "/v1/permissions"
			if tt.dry {
				path += "?dry_run=1"
			}
			rec := f.do(t, http.MethodPut, path, f.rootTok, string(body))
			if rec.Code != tt.status {
				t.Fatalf("PUT = %d %s, want %d", rec.Code, rec.Body, tt.status)
			}
			if tt.code != "" {
				assertErrorBody(t, rec, tt.status, tt.code)
			}
			after := decodeBody[schema.PermissionsResponseV1](t, f.do(t, http.MethodGet, "/v1/permissions", f.rootTok, ""))
			if v := limitOf(t, after, tt.limit); !reflect.DeepEqual(v.Value, tt.value) {
				t.Errorf("%s = %+v, want value %v", tt.limit, v, tt.value)
			}
		})
	}
	if code, e, _ := f.putLimits(t, f.aliceTok, limitSet(schema.LimitTemporaryRoomsOwnedPerPerson, 0)); code != http.StatusForbidden {
		t.Errorf("a member's write = %d %+v, want 403", code, e)
	}
}

// Each limit at 0 is none allowed, through the act it bounds.
func TestPermissionsLimitsZeroBinds(t *testing.T) {
	t.Run("member links per hour", func(t *testing.T) {
		f := newLimitsFixture(t)
		if code, e, _ := f.putLimits(t, f.rootTok, limitSet(schema.LimitMemberLinksPerHour, 1)); code != http.StatusOK {
			t.Fatalf("lower = %d %+v", code, e)
		}
		if n, status, c := f.aliceLinks(t, 3); n != 1 || status != http.StatusTooManyRequests || c != schema.ErrorCodeRateLimited {
			t.Errorf("alice made %d links, then %d %s; want 1, then 429", n, status, c)
		}
		g := newLimitsFixture(t)
		if code, e, _ := g.putLimits(t, g.rootTok, limitSet(schema.LimitMemberLinksPerHour, 0)); code != http.StatusOK {
			t.Fatalf("set 0 = %d %+v", code, e)
		}
		if n, status, _ := g.aliceLinks(t, 3); n != 0 || status != http.StatusTooManyRequests {
			t.Errorf("at 0, alice made %d links, then %d; want none, 429", n, status)
		}
	})
	t.Run("member link allowance", func(t *testing.T) {
		f := newLimitsFixture(t)
		if code, e, _ := f.putLimits(t, f.rootTok, limitSet(schema.LimitMemberLinkAllowance, 0)); code != http.StatusOK {
			t.Fatalf("set 0 = %d %+v", code, e)
		}
		if n, status, c := f.aliceLinks(t, 3); n != 0 || status != http.StatusForbidden || c != schema.ErrorCodeInviteAllowanceExceeded {
			t.Errorf("at 0, alice made %d links, then %d %s; want none", n, status, c)
		}
		// A holder of manage_members has no allowance, 0 included.
		if rec := f.do(t, http.MethodPost, "/v2/invites", f.rootTok, `{"kind":"member"}`); rec.Code != http.StatusCreated {
			t.Errorf("the owner's link at allowance 0 = %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("channels per day", func(t *testing.T) {
		f := newLimitsFixture(t)
		if code, e, _ := f.putLimits(t, f.rootTok, limitSet(schema.LimitChannelsPerDay, 0)); code != http.StatusOK {
			t.Fatalf("set 0 = %d %+v", code, e)
		}
		rec := f.do(t, http.MethodPost, "/v1/channels", f.aliceTok, `{"name":"mine","visibility":"public"}`)
		assertErrorBody(t, rec, http.StatusTooManyRequests, schema.ErrorCodeRateLimited)
		if !strings.Contains(rec.Body.String(), "at most 0 times") {
			t.Errorf("refusal %s, want it to say 0", rec.Body)
		}
		if rec := f.do(t, http.MethodPost, "/v1/channels", f.rootTok, `{"name":"ours","visibility":"public"}`); rec.Code != http.StatusCreated {
			t.Errorf("a holder of manage_channels at 0 = %d %s, want created", rec.Code, rec.Body)
		}
	})
}

// A stored value the server cannot read refuses the act (fail closed), and
// the owner repairs it with a clear.
// corruptLimit stores a value for limit that no read accepts, behind the
// store's back, as a damaged or hand-edited database would hold it.
func (f *inviteFixture) corruptLimit(t *testing.T, limit schema.PermissionLimit) {
	t.Helper()
	path, ok := testDBPaths.Load(f.srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`INSERT INTO permission_limits (name, value, set_by, set_at) VALUES (?, 'lots', 'system', 0)`, string(limit)); err != nil {
		t.Fatal(err)
	}
}

func TestPermissionsLimitsUnreadable(t *testing.T) {
	f := newLimitsFixture(t)
	f.corruptLimit(t, schema.LimitMemberLinksPerHour)
	if rec := f.do(t, http.MethodPost, "/v2/invites", f.aliceTok, `{"kind":"member"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("a link under an unreadable limit = %d %s, want 500", rec.Code, rec.Body)
	}
	if code, e, _ := f.putLimits(t, f.rootTok, limitClear(schema.LimitMemberLinksPerHour)); code != http.StatusOK {
		t.Fatalf("repair = %d %+v", code, e)
	}
	if rec := f.do(t, http.MethodPost, "/v2/invites", f.aliceTok, `{"kind":"member"}`); rec.Code != http.StatusCreated {
		t.Errorf("after the repair = %d %s", rec.Code, rec.Body)
	}
}

// TestAdminSetPermissionsLimitsFullChain is the rule 3 chain for the door's
// set_permissions carrying limits: no new gate, the existing approval. The
// agent reads the block directly (get_permissions), submits a lowering,
// which raises an approval that is notified; nothing changes until the
// owner decides it, the agent runs it once, the limit is stored, and the
// trail says so in order, the permissions_changed row naming the limit.
func TestAdminSetPermissionsLimitsFullChain(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermChangeServerSettings)
	rec := d.do(t, http.MethodPost, "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionGetPermissions, nil, `{}`, ""))
	result := decodeBody[schema.AdminActionResultV1](t, rec)
	var doc schema.PermissionsResponseV1
	if rec.Code != http.StatusOK || result.Status != schema.AdminActionRan || json.Unmarshal(result.Result, &doc) != nil {
		t.Fatalf("get_permissions = %d %+v", rec.Code, result)
	}
	if v := limitOf(t, doc, schema.LimitChannelsPerDay); !limitIs(v.Effective, store.DefaultChannelsPerDay) {
		t.Fatalf("the door's block = %+v", v)
	}

	params := fmt.Sprintf(`{"revision":%d,"limits":[{"limit":"channels_per_day","value":2}]}`, doc.Revision)
	id := d.submitGated(t, submitBody(schema.AdminActionSetPermissions, nil, params, "fewer channels"))
	d.waitNtfy(t, 1, "approval request")
	// The decider sees the limit and its value, as for any parameters.
	a, err := d.srv.store.ApprovalByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.Body, `"limits":[{"limit":"channels_per_day","value":2}]`) {
		t.Errorf("approval body does not show the limit:\n%s", a.Body)
	}
	if n, _ := d.srv.store.ChannelsPerDay(ctx); n != store.DefaultChannelsPerDay {
		t.Fatalf("channels_per_day = %d before the decision", n)
	}
	d.decide(t, id, "run")
	d.waitNtfy(t, 2, "approval resolution")
	rec = d.run(t, id, d.agentTok)
	res := decodeBody[schema.AdminActionResultV1](t, rec)
	if rec.Code != http.StatusOK || res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusOK {
		t.Fatalf("run = %d %+v", rec.Code, res)
	}
	if n, err := d.srv.store.ChannelsPerDay(ctx); err != nil || n != 2 {
		t.Fatalf("channels_per_day = %d (%v) after the run, want 2", n, err)
	}

	agentA, rootA := fmt.Sprintf("principal:%d", d.agent.ID), fmt.Sprintf("principal:%d", d.root.ID)
	subject := fmt.Sprintf("approval:%d", id)
	var chain []string
	for _, e := range d.audit(t) {
		switch {
		case e.Subject == subject && (e.Action == store.AuditApprovalCreated || e.Action == store.AuditAdminActionRequested ||
			e.Action == "notify_sent" || e.Action == store.AuditDecisionCast || e.Action == store.AuditApprovalResolved ||
			e.Action == store.AuditAdminActionRan || e.Action == store.AuditAdminActionRefused):
			chain = append(chain, e.Action+" "+e.Actor)
		case e.Action == store.AuditPermissionsChanged && strings.Contains(e.Detail, "limit.channels_per_day=default->2"):
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	want := []string{
		store.AuditApprovalCreated + " " + agentA,
		store.AuditAdminActionRequested + " " + agentA,
		"notify_sent system",
		store.AuditDecisionCast + " " + rootA,
		store.AuditApprovalResolved + " system",
		"notify_sent system",
		store.AuditPermissionsChanged + " " + agentA,
		store.AuditAdminActionRan + " " + agentA,
	}
	if strings.Join(chain, "|") != strings.Join(want, "|") {
		t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
	}
}

// TestMemberLinkRequestLimitFullChain is the link-request chain (request,
// notify, resolve, claim, audit) with the allowance absent, lowered and 0
// (ADR-014 amendment, the approval-path tripwire): the claim re-reads the
// allowance under its write lock, so a lowered one binds an approval made
// before it.
func TestMemberLinkRequestLimitFullChain(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	for _, tt := range []struct {
		name      string
		allowance *int64 // nil: absent
		wantClaim int
	}{
		{"absent", nil, http.StatusOK},
		{"lowered to 1", n(1), http.StatusOK},
		{"0", n(0), http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := newLinkFixture(t)
			req := l.mustRequest(t)
			l.waitPushes(t, 1, "the request")
			if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
				t.Fatalf("approve = %d %s", rec.Code, rec.Body)
			}
			l.waitPushes(t, 2, "the resolution")
			// The owner lowers the allowance after the approval.
			if tt.allowance != nil {
				if code, e, _ := l.putLimits(t, l.rootTok, limitSet(schema.LimitMemberLinkAllowance, *tt.allowance)); code != http.StatusOK {
					t.Fatalf("lower = %d %+v", code, e)
				}
			}
			rec := l.claim(t, l.beaTok, req.ID)
			if rec.Code != tt.wantClaim {
				t.Fatalf("claim = %d %s, want %d", rec.Code, rec.Body, tt.wantClaim)
			}
			if tt.wantClaim != http.StatusOK {
				assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeInviteAllowanceExceeded)
			}
			var chain []string
			for _, e := range l.audit(t) {
				if e.Subject != fmt.Sprintf("approval:%d", req.ApprovalID) {
					continue
				}
				switch e.Action {
				case store.AuditApprovalCreated, schema.AuditActionLinkRequested, store.AuditDecisionCast, store.AuditApprovalResolved, schema.AuditActionLinkRequestClaimed:
					chain = append(chain, e.Action)
				}
			}
			want := []string{store.AuditApprovalCreated, schema.AuditActionLinkRequested, store.AuditDecisionCast, store.AuditApprovalResolved}
			if tt.wantClaim == http.StatusOK {
				want = append(want, schema.AuditActionLinkRequestClaimed)
			}
			if strings.Join(chain, "|") != strings.Join(want, "|") {
				t.Errorf("audit chain = %q, want %q", chain, want)
			}
		})
	}
}

// An unreadable member link allowance refuses every member link (fail
// closed), and whoami, which only reports what is left of it, still answers:
// none (issue #3156, S2).
func TestWhoAmIUnderAnUnreadableAllowance(t *testing.T) {
	f := newLimitsFixture(t)
	f.corruptLimit(t, schema.LimitMemberLinkAllowance)
	rec := f.do(t, http.MethodGet, "/v1/whoami", f.aliceTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("whoami = %d %s, want 200", rec.Code, rec.Body)
	}
	if got := decodeBody[schema.WhoAmIResponseV1](t, rec).InvitesRemaining; got == nil || *got != 0 {
		t.Errorf("invites_remaining = %v, want 0", got)
	}
	if rec := f.do(t, http.MethodPost, "/v2/invites", f.aliceTok, `{"kind":"member"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("a link under an unreadable allowance = %d %s, want 500", rec.Code, rec.Body)
	}
}

// A lowered member_links_per_hour holds however the other creations that
// share the per-person create bucket are interleaved with member links:
// device links (POST /v1/sign-in-links/mine) spend from that bucket at the
// configured rate, and must not refill the member-link budget (issue #3156,
// S1). The clock is the limiter's (f.advance), so an hour passes in steps.
func TestMemberLinksPerHourHoldsBesideDeviceLinks(t *testing.T) {
	const (
		link   = "/v2/invites"
		device = "/v1/sign-in-links/mine"
	)
	type step struct {
		advance time.Duration
		path    string
		limited bool // answered 429 rate_limited
	}
	tests := []struct {
		name    string
		perHour int64
		steps   []step
	}{
		{"lowered to two", 2, []step{
			{0, link, false},
			{0, device, false},
			{time.Second, link, false},
			{time.Second, device, false},
			{time.Second, link, true},
			// Under the old shared bucket each device link refilled it at
			// the configured rate; now the member-link budget refills at
			// two an hour whatever else is made.
			{5 * time.Minute, device, false},
			{0, link, true},
			{10 * time.Minute, device, false},
			{0, link, true},
			{10 * time.Minute, device, false},
			{0, link, true},
			// Thirty minutes in: one link's worth is back, and only one.
			{5 * time.Minute, link, false},
			{0, device, false},
			{0, link, true},
		}},
		{"lowered to none", 0, []step{
			{0, link, true},
			// The shared bucket is untouched: creations it alone limits go on.
			{0, device, false},
			{time.Hour, link, true},
			{0, device, false},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newLimitsFixture(t)
			limits := looseInviteLimits()
			limits.createPerPrincipal = inviteLimit{"create_per_principal", 1000, time.Hour}
			f.srv.setInviteLimits(limits)
			if code, e, _ := f.putLimits(t, f.rootTok, limitSet(schema.LimitMemberLinksPerHour, tt.perHour)); code != http.StatusOK {
				t.Fatalf("lower = %d %+v", code, e)
			}
			for i, s := range tt.steps {
				f.advance(s.advance)
				body := `{"kind":"member"}`
				if s.path == device {
					body = "{}"
				}
				rec := f.do(t, http.MethodPost, s.path, f.aliceTok, body)
				// A device link may be refused after the limiter by the
				// store (alice's session has no recent proof); the limiter
				// has spent its token by then, which is all this step needs.
				if limited := rec.Code == http.StatusTooManyRequests; limited != s.limited {
					t.Fatalf("step %d: POST %s = %d %s, want limited %v", i, s.path, rec.Code, rec.Body, s.limited)
				}
				if s.limited {
					assertErrorBody(t, rec, http.StatusTooManyRequests, schema.ErrorCodeRateLimited)
				} else if s.path == link && rec.Code != http.StatusCreated {
					t.Fatalf("step %d: member link = %d %s, want 201", i, rec.Code, rec.Body)
				}
			}
		})
	}
}
