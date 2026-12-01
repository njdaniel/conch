package server

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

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
			f.srv.beforeAuthorityWrite = func() { f.setOperatorCells(t, false, tt.off...) }
			rec := f.do(t, tt.method, path, f.op2Tok, body)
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
			f.srv.beforeAuthorityWrite = func() {}
			rec := f.do(t, tt.method, path, f.op2Tok, body)
			if rec.Code >= 300 {
				t.Fatalf("control request: status %d, body %s", rec.Code, rec.Body)
			}
			if !wrote() {
				t.Errorf("%s did not write with %s in place", tt.name, tt.perm)
			}
		})
	}
}
