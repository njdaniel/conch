package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// setOperatorCells sets the operator cell of each of perms, as the owner. A
// withdrawal in the race below uses it to remove a permission after the route
// guard let the request through, so the store's own question has a different
// answer (issue #2306, permissions-v2 G04).
func (f *adminFixture) setOperatorCells(t *testing.T, granted bool, perms ...schema.Permission) {
	t.Helper()
	ctx := context.Background()
	doc, err := f.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision}
	for _, p := range perms {
		req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: p, Role: schema.PermissionRoleOperator, Granted: granted})
	}
	if _, err := f.srv.store.PutPermissions(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, req, time.Now()); err != nil {
		t.Fatalf("set operator cells %v to %v: %v", perms, granted, err)
	}
}

// TestAuthorityWriteRechecksPermissionInTx removes the operator's permission
// after the route guard let the request through and before the store's write
// transaction: the write must be refused with the guard's own answer, and
// nothing may change (G04, ADR-010 D7). The control row runs the same request
// with the permission left in place and must succeed, so a refusal is the
// permission's and not the request's.
func TestAuthorityWriteRechecksPermissionInTx(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name   string
		method string
		perm   schema.Permission
		// off is every operator cell removed with perm: act_as_members needs
		// manage_members, so the document refuses one without the other.
		off []schema.Permission
		// grantFirst gives operators perm before the request: change_server_settings
		// is off for them by default.
		grantFirst bool
		// setup returns the path and body of the request, and a function that
		// reports whether the write happened.
		setup func(t *testing.T, f *adminFixture) (path, body string, wrote func() bool)
	}{
		{
			name: "credential create", method: http.MethodPost, perm: schema.PermActAsMembers, off: []schema.Permission{schema.PermActAsMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				count := func() int {
					cs, err := f.srv.store.ListCredentials(ctx, f.alice.ID)
					if err != nil {
						t.Fatal(err)
					}
					return len(cs)
				}
				before := count()
				return fmt.Sprintf("/v1/principals/%d/credentials", f.alice.ID), `{"label":"raced"}`,
					func() bool { return count() != before }
			},
		},
		{
			name: "credential revoke", method: http.MethodDelete, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				c, _, err := f.srv.store.CreateCredential(ctx, "system", f.alice.ID, "to-revoke", nil)
				if err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("/v1/credentials/%d", c.ID), "", func() bool {
					cs, err := f.srv.store.ListCredentials(ctx, f.alice.ID)
					if err != nil {
						t.Fatal(err)
					}
					for _, got := range cs {
						if got.ID == c.ID {
							return got.RevokedAt != nil
						}
					}
					return false
				}
			},
		},
		{
			name: "hook create", method: http.MethodPost, perm: schema.PermActAsMembers, off: []schema.Permission{schema.PermActAsMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				count := func() int {
					hs, err := f.srv.store.ListHooks(ctx)
					if err != nil {
						t.Fatal(err)
					}
					return len(hs)
				}
				before := count()
				return "/v1/hooks", fmt.Sprintf(`{"channel":"general","principal":%d,"label":"raced"}`, f.alice.ID),
					func() bool { return count() != before }
			},
		},
		{
			name: "disable", method: http.MethodPost, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return fmt.Sprintf("/v1/principals/%d/disable", f.alice.ID), "", func() bool {
					p, err := f.srv.store.PrincipalByID(ctx, f.alice.ID)
					if err != nil {
						t.Fatal(err)
					}
					return p.DisabledAt != nil
				}
			},
		},
		{
			name: "manifest write", method: http.MethodPut, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return fmt.Sprintf("/v1/principals/%d/manifest", f.bot.ID),
					`{"display_name":"Raced","tier":"A","capabilities":["messages.read"]}`,
					func() bool {
						m, err := f.srv.store.AgentManifestByPrincipal(ctx, f.bot.ID)
						return err == nil && m.DisplayName == "Raced"
					}
			},
		},
		{
			name: "invite permission", method: http.MethodPut, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return fmt.Sprintf("/v1/principals/%d/invite-permission", f.alice.ID), `{"may_invite":true}`,
					func() bool {
						p, err := f.srv.store.PrincipalByID(ctx, f.alice.ID)
						if err != nil {
							t.Fatal(err)
						}
						return p.MayInvite
					}
			},
		},
		{
			name: "invite settings", method: http.MethodPut, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return "/v1/invites/settings", `{"paused":true}`, func() bool {
					paused, err := f.srv.store.InvitesPaused(ctx)
					if err != nil {
						t.Fatal(err)
					}
					return paused
				}
			},
		},
		{
			name: "join settings", method: http.MethodPut, perm: schema.PermChangeServerSettings, off: []schema.Permission{schema.PermChangeServerSettings}, grantFirst: true,
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				paused := func() bool {
					s, _, err := f.srv.store.JoinSettings(ctx)
					if err != nil {
						t.Fatal(err)
					}
					return s.JoiningPaused
				}
				return "/v1/join/settings", `{"joining_paused":true}`, paused
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name+"/permission removed in the gap", func(t *testing.T) {
			f := newAdminFixture(t)
			if tt.grantFirst {
				f.setOperatorCells(t, true, tt.perm)
			}
			path, body, wrote := tt.setup(t, f)
			rec := f.doRacing(t, tt.method, path, f.op2Tok, body, func() { f.setOperatorCells(t, false, tt.off...) })
			assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodePermissionDenied)
			if wrote() {
				t.Errorf("%s wrote although %s was removed before the transaction", tt.name, tt.perm)
			}
		})
		t.Run(tt.name+"/permission kept", func(t *testing.T) {
			f := newAdminFixture(t)
			if tt.grantFirst {
				f.setOperatorCells(t, true, tt.perm)
			}
			path, body, wrote := tt.setup(t, f)
			rec := f.doRacing(t, tt.method, path, f.op2Tok, body, func() {})
			if rec.Code >= 300 {
				t.Fatalf("control request: status %d, body %s", rec.Code, rec.Body)
			}
			if !wrote() {
				t.Errorf("%s did not write with %s in place", tt.name, tt.perm)
			}
		})
	}
}

// raceBody runs gap on its first Read: the handlers read the body after the
// route guard has decided and before the store's write, so gap lands exactly
// between the two, as a real concurrent change would.
type raceBody struct {
	io.Reader
	once sync.Once
	gap  func()
}

func (b *raceBody) Read(p []byte) (int, error) {
	b.once.Do(b.gap)
	return b.Reader.Read(p)
}

// doRacing sends the request and runs gap after the route guard let it
// through and before the write: on the body's first read when the request has
// a body, else at beforeAuthorityWrite.
func (f *adminFixture) doRacing(t *testing.T, method, path, token, body string, gap func()) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader = strings.NewReader(body)
	if body != "" {
		rd = &raceBody{Reader: rd, gap: gap}
	} else {
		f.srv.beforeAuthorityWrite = gap
		t.Cleanup(func() { f.srv.beforeAuthorityWrite = nil })
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// TestOwnerMarkReadInTxForAuthorityWrites is the owner-protection half of
// G04: a second owner who loses the owner mark after the route guard, and
// before the write, no longer acts on an owner. The guard read the mark
// before the body was read; the write must read it again.
func TestOwnerMarkReadInTxForAuthorityWrites(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name, method string
		path         func(f *adminFixture) string
		body         string
		wrote        func(t *testing.T, f *adminFixture) bool
	}{
		{"credential create", http.MethodPost,
			func(f *adminFixture) string { return fmt.Sprintf("/v1/principals/%d/credentials", f.root.ID) }, `{"label":"stolen"}`,
			func(t *testing.T, f *adminFixture) bool {
				cs, err := f.srv.store.ListCredentials(ctx, f.root.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range cs {
					if c.Label == "stolen" {
						return true
					}
				}
				return false
			}},
		{"hook create", http.MethodPost,
			func(f *adminFixture) string { return "/v1/hooks" }, `{"channel":"general","principal":%d}`,
			func(t *testing.T, f *adminFixture) bool {
				hs, err := f.srv.store.ListHooks(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return len(hs) > 0
			}},
		{"invite permission", http.MethodPut,
			func(f *adminFixture) string { return fmt.Sprintf("/v1/principals/%d/invite-permission", f.root.ID) }, `{"may_invite":true}`,
			func(t *testing.T, f *adminFixture) bool {
				ev, err := f.srv.store.LastAuditEvent(ctx, store.AuditInvitePermissionChanged)
				return err == nil && ev.Subject == fmt.Sprintf("principal:%d", f.root.ID)
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAdminFixture(t)
			body := tt.body
			if strings.Contains(body, "%d") {
				body = fmt.Sprintf(body, f.root.ID)
			}
			demote := func() {
				no := false
				if _, err := f.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, f.own2.ID, store.RoleOperator, &no); err != nil {
					t.Errorf("demote own2: %v", err)
				}
			}
			rec := f.doRacing(t, tt.method, tt.path(f), f.own2Tok, body, demote)
			assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
			if tt.wrote(t, f) {
				t.Errorf("%s wrote on an owner after the actor lost the owner mark", tt.name)
			}
		})
	}
}
