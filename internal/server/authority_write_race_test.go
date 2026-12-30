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
				// The writer is the bot's sponsor: only an owner, the
				// sponsor or the host widens a manifest (issue #3150).
				if _, err := f.srv.store.SetAgentSponsor(ctx, "system", 0, f.bot.ID, f.op2.ID); err != nil {
					t.Fatal(err)
				}
				// The host writes the grant first, so the raced write only
				// renames: the sponsor's own widening would be held for
				// approval (issue #3151), and the permission check in the
				// transaction is what is under test here.
				if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.bot.ID, schema.PutAgentManifestRequestV1{
					DisplayName: "Seeded", Tier: schema.AgentTierA, Capabilities: []schema.Capability{schema.CapabilityMessagesRead},
				}); err != nil {
					t.Fatal(err)
				}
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
			name: "legacy channel create", method: http.MethodPost, perm: schema.PermManageChannels, off: []schema.Permission{schema.PermManageChannels},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				count := func() int {
					channels, err := f.srv.store.ListChannels(ctx)
					if err != nil {
						t.Fatal(err)
					}
					return len(channels)
				}
				before := count()
				return "/v0/channels", `{"name":"raced-channel"}`, func() bool { return count() != before }
			},
		},
		{
			name: "legacy principal create", method: http.MethodPost, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return "/v0/principals", `{"kind":"human","name":"raced-person"}`, func() bool {
					principals, err := f.srv.store.ListPrincipals(ctx, store.PrincipalFilter{NamePrefix: "raced-person", Limit: 1}, time.Now())
					return err == nil && len(principals) != 0
				}
			},
		},
		{
			name: "net create", method: http.MethodPost, perm: schema.PermManageChannels, off: []schema.Permission{schema.PermManageChannels},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return "/v1/channels/general/nets", `{"name":"raced"}`, func() bool {
					nets, err := f.srv.store.ListNets(ctx, f.general.ID)
					if err != nil {
						t.Fatal(err)
					}
					for _, n := range nets {
						if n.Name == "raced" {
							return true
						}
					}
					return false
				}
			},
		},
		{
			name: "net archive", method: http.MethodDelete, perm: schema.PermManageChannels, off: []schema.Permission{schema.PermManageChannels},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				if _, err := f.srv.store.CreateNet(ctx, "system", f.general.ID, "raced", f.root.ID); err != nil {
					t.Fatal(err)
				}
				return "/v1/channels/general/nets/raced", "", func() bool {
					nets, err := f.srv.store.ListNets(ctx, f.general.ID)
					if err != nil {
						t.Fatal(err)
					}
					for _, n := range nets {
						if n.Name == "raced" {
							return false
						}
					}
					return true
				}
			},
		},
		{
			name: "net member put", method: http.MethodPut, perm: schema.PermManageChannels, off: []schema.Permission{schema.PermManageChannels},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				n, err := f.srv.store.CreateNet(ctx, "system", f.general.ID, "raced", f.root.ID)
				if err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("/v1/channels/general/nets/raced/members/%d", f.alice.ID), `{"role":"monitor"}`, func() bool {
					members, err := f.srv.store.ListNetMembers(ctx, n.ID)
					if err != nil {
						t.Fatal(err)
					}
					for _, m := range members {
						if m.PrincipalID == f.alice.ID {
							return true
						}
					}
					return false
				}
			},
		},
		{
			name: "net member remove", method: http.MethodDelete, perm: schema.PermManageChannels, off: []schema.Permission{schema.PermManageChannels},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				n, err := f.srv.store.CreateNet(ctx, "system", f.general.ID, "raced", f.root.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.srv.store.PutNetMember(ctx, "system", f.general.ID, n.Name, f.alice.ID, schema.NetRoleMember, f.root.ID); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("/v1/channels/general/nets/raced/members/%d", f.alice.ID), "", func() bool {
					members, err := f.srv.store.ListNetMembers(ctx, n.ID)
					if err != nil {
						t.Fatal(err)
					}
					for _, m := range members {
						if m.PrincipalID == f.alice.ID {
							return false
						}
					}
					return true
				}
			},
		},
		{
			name: "guest end", method: http.MethodPost, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return fmt.Sprintf("/v1/guests/%d/end", f.guest.ID), "", func() bool {
					visit, err := f.srv.store.GuestVisitOf(ctx, f.guest.ID)
					return err == nil && visit.State != schema.GuestStateActive
				}
			},
		},
		{
			name: "guests end", method: http.MethodPost, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return "/v1/guests/end", `{"dry_run":false}`, func() bool {
					visit, err := f.srv.store.GuestVisitOf(ctx, f.guest.ID)
					return err == nil && visit.State != schema.GuestStateActive
				}
			},
		},
		{
			name: "conversion permit", method: http.MethodPost, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				return fmt.Sprintf("/v1/guests/%d/conversion-permit", f.guest.ID), `{}`, func() bool {
					_, err := f.srv.store.LastAuditEvent(ctx, store.AuditConversionPermitIssued)
					return err == nil
				}
			},
		},
		{
			name: "sign-in link close", method: http.MethodDelete, perm: schema.PermManageMembers, off: []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers},
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				link, err := f.srv.store.CreateSignInLink(ctx, "system", f.root.ID, f.alice.ID, schema.CreateSignInLinkRequestV1{}, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("/v1/sign-in-links/%d", link.SignInLink.ID), "", func() bool {
					event, err := f.srv.store.LastAuditEvent(ctx, store.AuditSignInLinkClosed)
					return err == nil && strings.Contains(event.Detail, fmt.Sprintf("sign_in_link=%d", link.SignInLink.ID))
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
		{
			name: "temporary-room settings", method: http.MethodPut, perm: schema.PermChangeServerSettings, off: []schema.Permission{schema.PermChangeServerSettings}, grantFirst: true,
			setup: func(t *testing.T, f *adminFixture) (string, string, func() bool) {
				enabled := func() bool {
					s, err := f.srv.store.TemporaryRoomSettings(ctx)
					if err != nil {
						t.Fatal(err)
					}
					return s.Enabled
				}
				return "/v1/temporary-rooms/settings", `{"enabled":true}`, enabled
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

// TestOwnerMarkReadInTxForRenameAndNetMember covers the two remaining owner
// snapshots from the route guard (issue #2316). The actor is an owner when the
// request enters, but not when its body has been read and the write begins.
func TestOwnerMarkReadInTxForRenameAndNetMember(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name, method, body string
		path               func(*adminFixture) string
		setup              func(*testing.T, *adminFixture)
		wrote              func(*testing.T, *adminFixture) bool
	}{
		{
			name: "rename principal", method: http.MethodPut, body: `{"name":"stolen-root"}`,
			path: func(f *adminFixture) string { return fmt.Sprintf("/v1/principals/%d/name", f.root.ID) },
			wrote: func(t *testing.T, f *adminFixture) bool {
				p, err := f.srv.store.PrincipalByID(ctx, f.root.ID)
				if err != nil {
					t.Fatal(err)
				}
				return p.Name != f.root.Name
			},
		},
		{
			name: "remove net member", method: http.MethodDelete,
			path: func(f *adminFixture) string {
				return fmt.Sprintf("/v1/channels/general/nets/raced/members/%d", f.root.ID)
			},
			setup: func(t *testing.T, f *adminFixture) {
				if _, err := f.srv.store.CreateNet(ctx, "system", f.general.ID, "raced", f.root.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := f.srv.store.PutNetMember(ctx, "system", f.general.ID, "raced", f.root.ID, schema.NetRoleMember, f.root.ID); err != nil {
					t.Fatal(err)
				}
			},
			wrote: func(t *testing.T, f *adminFixture) bool {
				n, err := f.srv.store.NetByName(ctx, f.general.ID, "raced")
				if err != nil {
					t.Fatal(err)
				}
				members, err := f.srv.store.ListNetMembers(ctx, n.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range members {
					if m.PrincipalID == f.root.ID {
						return false
					}
				}
				return true
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAdminFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			demote := func() {
				no := false
				if _, err := f.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, f.own2.ID, store.RoleOperator, &no); err != nil {
					t.Errorf("demote own2: %v", err)
				}
			}
			rec := f.doRacing(t, tt.method, tt.path(f), f.own2Tok, tt.body, demote)
			assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
			if tt.wrote(t, f) {
				t.Errorf("%s wrote on an owner after the actor lost the owner mark", tt.name)
			}
		})
	}
}
