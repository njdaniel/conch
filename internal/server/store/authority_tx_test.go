package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestAuthorityWritesRequirePermissionInTx is issue #2306 (permissions-v2
// G04): each authority write asks for its permission inside its own
// transaction. A member holds none of them and is refused with a
// *PermissionError naming the permission; an operator holds them and an owner
// holds everything, and both write; the system (a host command, or --auth
// off) names no principal and writes as before; and an operator whose cell
// was removed after it was last asked is refused too.
func TestAuthorityWritesRequirePermissionInTx(t *testing.T) {
	var seq int
	type env struct {
		f *standingFixture
	}
	// fresh makes a human the write can act on.
	fresh := func(t *testing.T, e env) Principal {
		t.Helper()
		seq++
		p, err := e.f.s.CreatePrincipal(e.f.ctx, PrincipalHuman, fmt.Sprintf("target-%d", seq))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	tests := []struct {
		name string
		perm schema.Permission
		// off is every operator cell removed with perm (act_as_members needs
		// manage_members, so the document takes both off together).
		off        []schema.Permission
		grantFirst bool
		write      func(t *testing.T, e env, actor string, actorID int64) error
	}{
		{"credential create", schema.PermActAsMembers, []schema.Permission{schema.PermActAsMembers}, false,
			func(t *testing.T, e env, actor string, _ int64) error {
				_, _, err := e.f.s.CreateCredential(e.f.ctx, actor, fresh(t, e).ID, "x", nil)
				return err
			}},
		{"credential rotate", schema.PermActAsMembers, []schema.Permission{schema.PermActAsMembers}, false,
			func(t *testing.T, e env, actor string, _ int64) error {
				c, _, err := e.f.s.CreateCredential(e.f.ctx, "system", fresh(t, e).ID, "x", nil)
				if err != nil {
					t.Fatal(err)
				}
				_, _, err = e.f.s.RotateCredential(e.f.ctx, actor, c.ID)
				return err
			}},
		{"credential renew", schema.PermActAsMembers, []schema.Permission{schema.PermActAsMembers}, false,
			func(t *testing.T, e env, actor string, actorID int64) error {
				oldExpiry := time.Now().Add(time.Hour)
				c, _, err := e.f.s.CreateCredential(e.f.ctx, "system", fresh(t, e).ID, "x", &oldExpiry)
				if err != nil {
					t.Fatal(err)
				}
				if actorID != 0 {
					if _, err := e.f.s.db.ExecContext(e.f.ctx, "UPDATE credentials SET issued_by = ? WHERE id = ?", actorID, c.ID); err != nil {
						t.Fatal(err)
					}
				}
				_, err = e.f.s.RenewCredential(e.f.ctx, actor, c.ID, time.Now().Add(2*time.Hour))
				return err
			}},
		{"credential revoke", schema.PermManageMembers, []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers}, false,
			func(t *testing.T, e env, actor string, _ int64) error {
				c, _, err := e.f.s.CreateCredential(e.f.ctx, "system", fresh(t, e).ID, "x", nil)
				if err != nil {
					t.Fatal(err)
				}
				return e.f.s.RevokeCredential(e.f.ctx, actor, c.ID)
			}},
		{"hook create", schema.PermActAsMembers, []schema.Permission{schema.PermActAsMembers}, false,
			func(t *testing.T, e env, actor string, _ int64) error {
				seq++
				_, err := e.f.s.CreateHookWithLabel(e.f.ctx, actor, fmt.Sprintf("tok-%d", seq), "", e.f.chanB.ID, fresh(t, e).ID)
				return err
			}},
		{"hook revoke", schema.PermManageMembers, []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers}, false,
			func(t *testing.T, e env, actor string, _ int64) error {
				seq++
				h, err := e.f.s.CreateHookWithLabel(e.f.ctx, "system", fmt.Sprintf("tok-%d", seq), "", e.f.chanB.ID, fresh(t, e).ID)
				if err != nil {
					t.Fatal(err)
				}
				return e.f.s.RevokeHook(e.f.ctx, actor, h.ID)
			}},
		{"disable", schema.PermManageMembers, []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers}, false,
			func(t *testing.T, e env, actor string, _ int64) error {
				_, err := e.f.s.DisablePrincipal(e.f.ctx, actor, fresh(t, e).ID)
				return err
			}},
		{"enable", schema.PermManageMembers, []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers}, false,
			func(t *testing.T, e env, actor string, _ int64) error {
				p := fresh(t, e)
				if _, err := e.f.s.DisablePrincipal(e.f.ctx, "system", p.ID); err != nil {
					t.Fatal(err)
				}
				_, err := e.f.s.EnablePrincipal(e.f.ctx, actor, p.ID)
				return err
			}},
		{"hide", schema.PermManageMembers, []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers}, false,
			func(t *testing.T, e env, actor string, _ int64) error {
				_, err := e.f.s.HidePrincipal(e.f.ctx, actor, fresh(t, e).ID, HideOptions{RefuseOperator: true})
				return err
			}},
		{"manifest write", schema.PermManageMembers, []schema.Permission{schema.PermActAsMembers, schema.PermManageMembers}, false,
			func(t *testing.T, e env, actor string, id int64) error {
				seq++
				// The operator writes for an agent it sponsors: only an
				// owner, the sponsor or the host widens a manifest (issue
				// #3150), and this is a widening write.
				var agent Principal
				var err error
				if id == e.f.op.ID {
					agent, err = e.f.s.CreateAgentSponsoredAs(e.f.ctx, "system", fmt.Sprintf("agent-%d", seq), id)
				} else {
					agent, err = e.f.s.CreatePrincipal(e.f.ctx, PrincipalAgent, fmt.Sprintf("agent-%d", seq))
				}
				if err != nil {
					t.Fatal(err)
				}
				_, _, err = e.f.s.PutAgentManifest(e.f.ctx, actor, agent.ID, schema.PutAgentManifestRequestV1{
					DisplayName: "Leviathan", Tier: schema.AgentTierA,
					Capabilities: []schema.Capability{schema.CapabilityMessagesRead},
				})
				// The sponsor's widening passed every check, the permission
				// among them, and is held for approval (issue #3151); with
				// no agent-scope approval channel named it is refused so.
				if errors.Is(err, ErrAgentScopeRequestsOff) {
					return nil
				}
				return err
			}},
		{"audit export", schema.PermReadAuditLog, []schema.Permission{schema.PermReadAuditLog}, true,
			func(t *testing.T, e env, actor string, _ int64) error {
				_, err := e.f.s.RecordAuditExport(e.f.ctx, actor, "after=0 limit=none upto=1")
				return err
			}},
		{"join settings", schema.PermChangeServerSettings, []schema.Permission{schema.PermChangeServerSettings}, true,
			func(t *testing.T, e env, actor string, actorID int64) error {
				paused := true
				_, err := e.f.s.PutJoinSettings(e.f.ctx, actor, actorID, schema.PutJoinSettingsRequestV1{JoiningPaused: &paused})
				return err
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := env{f: newStandingFixture(t)}
			f := e.f
			set := func(granted bool, perms ...schema.Permission) {
				t.Helper()
				doc, err := f.s.Permissions(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				req := schema.PutPermissionsRequestV1{Revision: doc.Revision}
				for _, p := range perms {
					req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: p, Role: schema.PermissionRoleOperator, Granted: granted})
				}
				if _, err := f.s.PutPermissions(f.ctx, principalActor(f.owner.ID), f.owner.ID, req, time.Now()); err != nil {
					t.Fatalf("set %v: %v", perms, err)
				}
			}
			if tt.grantFirst {
				set(true, tt.perm)
			}
			denied := func(t *testing.T, err error) {
				t.Helper()
				var pe *PermissionError
				if !errors.Is(err, ErrPermissionDenied) || !errors.As(err, &pe) || pe.Permission != tt.perm {
					t.Fatalf("err = %v, want ErrPermissionDenied naming %s", err, tt.perm)
				}
			}
			for _, who := range []struct {
				name string
				p    *Principal
			}{{"owner", &f.owner}, {"operator", &f.op}} {
				if err := tt.write(t, e, principalActor(who.p.ID), who.p.ID); err != nil {
					t.Errorf("%s holding %s: %v", who.name, tt.perm, err)
				}
			}
			// The host: a name that is no principal is not asked, and join
			// settings take actor 0 as the system.
			if err := tt.write(t, e, "system", 0); err != nil {
				t.Errorf("system: %v", err)
			}
			denied(t, tt.write(t, e, principalActor(f.member.ID), f.member.ID))
			// An actor that is neither "system" nor a principal names nobody
			// the store can ask, and is refused (join settings name their actor by id,
			// the manifest write has an earlier refusal for a non-person).
			if tt.name != "join settings" && tt.name != "manifest write" {
				denied(t, tt.write(t, e, "someone-else", 0))
			}
			set(false, tt.off...)
			denied(t, tt.write(t, e, principalActor(f.op.ID), f.op.ID))
			// An owner holds everything whatever the document says.
			if err := tt.write(t, e, principalActor(f.owner.ID), f.owner.ID); err != nil {
				t.Errorf("owner after the cell was removed: %v", err)
			}
		})
	}
}
