package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Agent sponsors in the store (Permissions V2 B5d, issue #3148): every agent
// has one, set at creation on every path; only an owner moves it; a sponsor's
// disable, hide or demotion pauses its agents in the same transaction; at use
// an agent whose sponsor may not sponsor holds nothing; and enabling never
// gets round any of it.

// sponsorFixture is aiAdminFixture with a second owner (owner2, who can sign
// in, so either owner may be disabled) and a second operator (op2).
type sponsorFixture struct {
	*aiAdminFixture
	owner2 Principal
	op2    Principal
	paused [][]int64
}

func newSponsorFixture(t *testing.T) *sponsorFixture {
	t.Helper()
	ctx := context.Background()
	f := &sponsorFixture{aiAdminFixture: newAIAdminFixture(t)}
	f.s.OnAgentsPaused(func(ids []int64) { f.paused = append(f.paused, ids) })
	yes := true
	var err error
	if f.owner2, err = f.s.CreatePrincipal(ctx, PrincipalHuman, "owner-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.owner2.ID, RoleOperator, &yes); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.CreateCredential(ctx, "system", f.owner2.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	if f.op2, err = f.s.CreatePrincipal(ctx, PrincipalHuman, "operator-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op2.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// agent makes an agent the host sponsors with sponsor.
func (f *sponsorFixture) agentOf(t *testing.T, name string, sponsor int64) Principal {
	t.Helper()
	a, err := f.s.CreateAgentSponsoredAs(context.Background(), "system", name, sponsor)
	if err != nil {
		t.Fatalf("create agent %s sponsored by %d: %v", name, sponsor, err)
	}
	return a
}

func (f *sponsorFixture) sponsorOf(t *testing.T, agentID int64) int64 {
	t.Helper()
	id, found, err := f.s.AgentSponsor(context.Background(), agentID)
	if err != nil || !found {
		t.Fatalf("sponsor of agent %d = %d, %v, %v; want a row", agentID, id, found, err)
	}
	return id
}

func (f *sponsorFixture) disabled(t *testing.T, id int64) bool {
	t.Helper()
	p, err := f.s.PrincipalByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p.DisabledAt != nil
}

// TestAgentSponsorAtCreation: every creation path gives the agent its sponsor
// in the creating transaction, audited beside principal_created, or makes no
// agent at all.
func TestAgentSponsorAtCreation(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// create makes the agent; want names the sponsor it must get, or 0
		// when the creation must be refused with ErrSponsorNotEligible.
		create  func(f *sponsorFixture) (Principal, error)
		want    func(f *sponsorFixture) int64
		audited bool
	}{
		{"an owner creates it", func(f *sponsorFixture) (Principal, error) {
			return f.s.CreatePrincipalAs(ctx, f.ownerA, PrincipalAgent, "a")
		}, func(f *sponsorFixture) int64 { return f.owner.ID }, true},
		{"an operator creates it", func(f *sponsorFixture) (Principal, error) {
			return f.s.CreatePrincipalAs(ctx, principalActor(f.op.ID), PrincipalAgent, "a")
		}, func(f *sponsorFixture) int64 { return f.op.ID }, true},
		{"the host, no sponsor named: the lowest-id owner", func(f *sponsorFixture) (Principal, error) {
			return f.s.CreatePrincipalAs(ctx, "system", PrincipalAgent, "a")
		}, func(f *sponsorFixture) int64 { return f.owner.ID }, true},
		{"the host names an operator", func(f *sponsorFixture) (Principal, error) {
			return f.s.CreateAgentSponsoredAs(ctx, "system", "a", f.op2.ID)
		}, func(f *sponsorFixture) int64 { return f.op2.ID }, true},
		{"the host names a member", func(f *sponsorFixture) (Principal, error) {
			return f.s.CreateAgentSponsoredAs(ctx, "system", "a", f.alice.ID)
		}, func(*sponsorFixture) int64 { return 0 }, true},
		{"the host names an agent", func(f *sponsorFixture) (Principal, error) {
			return f.s.CreateAgentSponsoredAs(ctx, "system", "a", f.agent.ID)
		}, func(*sponsorFixture) int64 { return 0 }, true},
		{"a principal actor names another sponsor", func(f *sponsorFixture) (Principal, error) {
			return f.s.CreateAgentSponsoredAs(ctx, f.ownerA, "a", f.op.ID)
		}, func(*sponsorFixture) int64 { return 0 }, true},
		{"the seeding path: the lowest-id owner, unaudited", func(f *sponsorFixture) (Principal, error) {
			return f.s.CreatePrincipal(ctx, PrincipalAgent, "a")
		}, func(f *sponsorFixture) int64 { return f.owner.ID }, false},
		{"the lowest-id owner is disabled: the next owner", func(f *sponsorFixture) (Principal, error) {
			if _, err := f.s.DisablePrincipal(ctx, principalActor(f.owner2.ID), f.owner.ID); err != nil {
				return Principal{}, err
			}
			return f.s.CreatePrincipalAs(ctx, "system", PrincipalAgent, "a")
		}, func(f *sponsorFixture) int64 { return f.owner2.ID }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSponsorFixture(t)
			a, err := tt.create(f)
			want := tt.want(f)
			if want == 0 {
				if !errors.Is(err, ErrSponsorNotEligible) {
					t.Fatalf("create = %+v, %v; want ErrSponsorNotEligible", a, err)
				}
				// Nothing was written: the name is free.
				if _, err := f.s.CreatePrincipalAs(ctx, "system", PrincipalAgent, "a"); err != nil {
					t.Fatalf("the refused creation left something behind: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := f.sponsorOf(t, a.ID); got != want {
				t.Errorf("sponsor = %d, want %d", got, want)
			}
			rows := auditRowsOf(t, f.s, schema.AuditActionAgentSponsorSet)
			var found bool
			for _, e := range rows {
				if e.Subject == principalActor(a.ID) {
					found = true
					if e.Detail != "sponsor="+principalActor(want) {
						t.Errorf("agent_sponsor_set detail = %q", e.Detail)
					}
				}
			}
			if found != tt.audited {
				t.Errorf("agent_sponsor_set written = %v, want %v", found, tt.audited)
			}
		})
	}
}

// TestNoAgentWithoutSponsor: with no owner who may sponsor, the host (and
// so every create under --auth=off) and the unaudited seeding path make the
// agent with no sponsor row, and it is refused at use until an owner
// reassigns it; nothing says it has a sponsor. A person is made as before.
func TestNoAgentWithoutSponsor(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		create func(s *Store) (Principal, error)
	}{
		{"the host", func(s *Store) (Principal, error) { return s.CreatePrincipalAs(ctx, "system", PrincipalAgent, "b") }},
		{"the seeding path", func(s *Store) (Principal, error) { return s.CreatePrincipal(ctx, PrincipalAgent, "a") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			agent, err := tt.create(s)
			if err != nil {
				t.Fatal(err)
			}
			if _, found, err := s.AgentSponsor(ctx, agent.ID); err != nil || found {
				t.Errorf("sponsor row = %v, %v; want none", found, err)
			}
			if ok, err := agentSponsorEligibleTx(ctx, s.db, agent.ID); err != nil || ok {
				t.Errorf("an agent with no sponsor at use = %v, %v; want refused", ok, err)
			}
			if rows := auditRowsOf(t, s, schema.AuditActionAgentSponsorSet); len(rows) != 0 {
				t.Errorf("agent_sponsor_set rows %+v, want none", rows)
			}
			if _, err := s.CreatePrincipal(ctx, PrincipalHuman, "c"); err != nil {
				t.Errorf("a person needs no sponsor: %v", err)
			}
		})
	}
}

// TestSponsorEligibility is D-B5-4: an enabled, visible, non-guest person
// who is an operator or an owner, and nobody else.
func TestSponsorEligibility(t *testing.T) {
	ctx := context.Background()
	f := newSponsorFixture(t)
	guest, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "visitor")
	if err != nil {
		t.Fatal(err)
	}
	disabledOp, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "operator-3")
	if err != nil {
		t.Fatal(err)
	}
	hiddenOp, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "operator-4")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		// A guest is never an operator; forced here, so the guest clause
		// alone decides.
		fmt.Sprintf(`UPDATE principals SET role = 'operator' WHERE id = %d`, guest.ID),
		fmt.Sprintf(`INSERT INTO guest_visits (principal_id, handle, origin, state, started_at, expires_at, idle_ms)
			VALUES (%d, 'visitor', 'address', 'active', 1, 99999999999999, 3600000)`, guest.ID),
		fmt.Sprintf(`UPDATE principals SET role = 'operator', disabled_at = 1 WHERE id = %d`, disabledOp.ID),
		fmt.Sprintf(`UPDATE principals SET role = 'operator', disabled_at = 1, hidden_at = 1 WHERE id = %d`, hiddenOp.ID),
	} {
		if _, err := f.s.db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	for _, tt := range []struct {
		name string
		id   int64
		want bool
	}{
		{"owner", f.owner.ID, true},
		{"operator", f.op.ID, true},
		{"member", f.alice.ID, false},
		{"agent", f.agent.ID, false},
		{"guest", guest.ID, false},
		{"disabled operator", disabledOp.ID, false},
		{"hidden operator", hiddenOp.ID, false},
		{"no such principal", 9999, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := sponsorEligibleTx(ctx, f.s.db, tt.id)
			if err != nil || got != tt.want {
				t.Errorf("eligible = %v, %v; want %v", got, err, tt.want)
			}
			// The reassignment answers the same.
			_, err = f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, f.agent.ID, tt.id)
			if tt.want != (err == nil) || (!tt.want && !errors.Is(err, ErrSponsorNotEligible)) {
				t.Errorf("reassign to %s = %v", tt.name, err)
			}
		})
	}
}

// TestSetAgentSponsor is rule 5: only an owner, read again in the write;
// an operator, a member, an agent and a sponsor who is not an owner are
// refused, and the target must be a visible agent.
func TestSetAgentSponsor(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		actor   func(f *sponsorFixture) (string, int64)
		target  func(f *sponsorFixture) int64
		sponsor func(f *sponsorFixture) int64
		want    error
	}{
		{"an owner", func(f *sponsorFixture) (string, int64) { return f.ownerA, f.owner.ID },
			func(f *sponsorFixture) int64 { return f.agent.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, nil},
		{"the host", func(*sponsorFixture) (string, int64) { return "system", 0 },
			func(f *sponsorFixture) int64 { return f.agent.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, nil},
		{"an operator", func(f *sponsorFixture) (string, int64) { return principalActor(f.op.ID), f.op.ID },
			func(f *sponsorFixture) int64 { return f.agent.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, ErrNotOwner},
		{"the sponsor itself, an operator", func(f *sponsorFixture) (string, int64) { return principalActor(f.op2.ID), f.op2.ID },
			func(f *sponsorFixture) int64 { return f.agentOf(t, "sponsored", f.op2.ID).ID }, func(f *sponsorFixture) int64 { return f.op2.ID }, ErrNotOwner},
		{"a member", func(f *sponsorFixture) (string, int64) { return principalActor(f.alice.ID), f.alice.ID },
			func(f *sponsorFixture) int64 { return f.agent.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, ErrNotOwner},
		{"an agent", func(f *sponsorFixture) (string, int64) { return principalActor(f.agent.ID), f.agent.ID },
			func(f *sponsorFixture) int64 { return f.agent.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, ErrNotOwner},
		{"an unnamed actor", func(*sponsorFixture) (string, int64) { return "link:1", 0 },
			func(f *sponsorFixture) int64 { return f.agent.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, ErrNotOwner},
		{"a person as target", func(f *sponsorFixture) (string, int64) { return f.ownerA, f.owner.ID },
			func(f *sponsorFixture) int64 { return f.alice.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, ErrNotAnAgent},
		{"no such target", func(f *sponsorFixture) (string, int64) { return f.ownerA, f.owner.ID },
			func(*sponsorFixture) int64 { return 9999 }, func(f *sponsorFixture) int64 { return f.op.ID }, ErrPrincipalNotFound},
		{"a member as sponsor", func(f *sponsorFixture) (string, int64) { return f.ownerA, f.owner.ID },
			func(f *sponsorFixture) int64 { return f.agent.ID }, func(f *sponsorFixture) int64 { return f.alice.ID }, ErrSponsorNotEligible},
		{"the owner mark removed before the write", func(f *sponsorFixture) (string, int64) {
			no := false
			if _, err := f.s.SetRole(ctx, principalActor(f.owner2.ID), f.owner2.ID, f.owner.ID, RoleOperator, &no); err != nil {
				t.Fatal(err)
			}
			return f.ownerA, f.owner.ID
		}, func(f *sponsorFixture) int64 { return f.agent.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, ErrNotOwner},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSponsorFixture(t)
			target, sponsor := tt.target(f), tt.sponsor(f)
			before, _, _ := f.s.AgentSponsor(ctx, target)
			actor, actorID := tt.actor(f)
			adm, err := f.s.SetAgentSponsor(ctx, actor, actorID, target, sponsor)
			if !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
				t.Fatalf("SetAgentSponsor = %v, want %v", err, tt.want)
			}
			moved := auditRowsOf(t, f.s, schema.AuditActionAgentSponsorReassigned)
			if tt.want != nil {
				if after, _, _ := f.s.AgentSponsor(ctx, target); after != before {
					t.Errorf("a refused move changed the sponsor %d -> %d", before, after)
				}
				if len(moved) != 0 {
					t.Errorf("a refused move was audited: %+v", moved)
				}
				return
			}
			if adm.SponsorID == nil || *adm.SponsorID != sponsor {
				t.Errorf("answer sponsor_id = %v, want %d", adm.SponsorID, sponsor)
			}
			if got := f.sponsorOf(t, target); got != sponsor {
				t.Errorf("stored sponsor = %d, want %d", got, sponsor)
			}
			want := fmt.Sprintf("from=%s to=%s", principalActor(before), principalActor(sponsor))
			if len(moved) != 1 || moved[0].Detail != want || moved[0].Actor != actor {
				t.Errorf("agent_sponsor_reassigned = %+v, want one by %s with %q", moved, actor, want)
			}
			// The same move again writes nothing.
			if _, err := f.s.SetAgentSponsor(ctx, actor, actorID, target, sponsor); err != nil {
				t.Fatal(err)
			}
			if n := len(auditRowsOf(t, f.s, schema.AuditActionAgentSponsorReassigned)); n != 1 {
				t.Errorf("a repeat move was audited: %d rows", n)
			}
		})
	}
}

// access seeds agentID with one live credential and one live hook made by
// each of actors ("" and "system" have no principal on record), and returns
// what says which of them still work.
func (f *sponsorFixture) access(t *testing.T, agentID int64, actors map[string]string) (live func() map[string]bool) {
	t.Helper()
	ctx := context.Background()
	creds, hooks := map[string]string{}, map[string]string{}
	for name, actor := range actors {
		_, tok, err := f.s.CreateCredential(ctx, actor, agentID, name, nil)
		if err != nil {
			t.Fatalf("credential by %s: %v", name, err)
		}
		creds[name] = tok
		hooks[name] = fmt.Sprintf("hook-%d-%s", agentID, name)
		if _, err := f.s.CreateHook(ctx, actor, hooks[name], f.ops.ID, agentID); err != nil {
			t.Fatalf("hook by %s: %v", name, err)
		}
	}
	return func() map[string]bool {
		out := map[string]bool{}
		for name := range actors {
			_, err := f.s.ResolveCredential(ctx, creds[name])
			out["credential by "+name] = err == nil
			_, err = f.s.HookByToken(ctx, hooks[name])
			out["hook by "+name] = err == nil
		}
		return out
	}
}

// TestSetAgentSponsorEndsAccess is issue #3416: a move from one sponsor to
// another revokes every live credential and hook of the agent, whoever made
// them, and audits each and their count; the same move again, and an agent's
// first sponsor, end nothing. Another agent of the old sponsor is untouched.
func TestSetAgentSponsorEndsAccess(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// from is the agent's sponsor before (nil: none), to after.
		from, to func(f *sponsorFixture) int64
		ended    bool
	}{
		{"operator to operator", func(f *sponsorFixture) int64 { return f.op.ID }, func(f *sponsorFixture) int64 { return f.op2.ID }, true},
		{"an owner takes it over", func(f *sponsorFixture) int64 { return f.op.ID }, func(f *sponsorFixture) int64 { return f.owner.ID }, true},
		{"the sponsor it has", func(f *sponsorFixture) int64 { return f.op.ID }, func(f *sponsorFixture) int64 { return f.op.ID }, false},
		{"its first sponsor", nil, func(f *sponsorFixture) int64 { return f.op.ID }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSponsorFixture(t)
			agent, other := f.agentOf(t, "mover", f.op.ID), f.agentOf(t, "stays", f.op.ID)
			if tt.from == nil {
				if _, err := f.s.db.Exec("DELETE FROM agent_sponsors WHERE agent_id = ?", agent.ID); err != nil {
					t.Fatal(err)
				}
			}
			makers := map[string]string{
				"the old sponsor": principalActor(f.op.ID),
				"the new sponsor": principalActor(f.op2.ID),
				"an owner":        f.ownerA,
				"the host":        "system",
			}
			live := f.access(t, agent.ID, makers)
			otherLive := f.access(t, other.ID, makers)

			adm, revoked, err := f.s.SetAgentSponsorRevoking(ctx, f.ownerA, f.owner.ID, agent.ID, tt.to(f))
			if err != nil {
				t.Fatal(err)
			}
			for what, ok := range live() {
				if ok == tt.ended {
					t.Errorf("%s: works = %v after the move, want %v", what, ok, !tt.ended)
				}
			}
			for what, ok := range otherLive() {
				if !ok {
					t.Errorf("the other agent's %s was revoked", what)
				}
			}
			wantEach, wantSummary := 0, 0
			if tt.ended {
				wantEach, wantSummary = len(makers), 1
			}
			if len(revoked) != wantEach || adm.LiveCredentials != len(makers)-wantEach {
				t.Errorf("revoked ids %v, live_credentials %d; want %d and %d", revoked, adm.LiveCredentials, wantEach, len(makers)-wantEach)
			}
			for action, want := range map[string]int{"credential_revoked": wantEach, "hook_revoked": wantEach, AuditAgentAccessRevoked: wantSummary} {
				var rows []AuditEvent
				for _, e := range auditRowsOf(t, f.s, action) {
					if strings.HasSuffix(e.Detail, " reason=sponsor changed") {
						rows = append(rows, e)
					}
				}
				if len(rows) != want {
					t.Errorf("%s rows = %+v, want %d", action, rows, want)
				}
				for _, e := range rows {
					if e.Actor != f.ownerA || e.Subject != principalActor(agent.ID) {
						t.Errorf("%s by %s on %s, want by the owner on the agent", action, e.Actor, e.Subject)
					}
					if action == AuditAgentAccessRevoked && e.Detail != "credentials=4 hooks=4 reason=sponsor changed" {
						t.Errorf("summary detail = %q", e.Detail)
					}
				}
			}
			// What is made after the move works, and the same move again
			// leaves it alone.
			_, tok, err := f.s.CreateCredential(ctx, f.ownerA, agent.ID, "after", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, again, err := f.s.SetAgentSponsorRevoking(ctx, f.ownerA, f.owner.ID, agent.ID, tt.to(f)); err != nil || len(again) != 0 {
				t.Errorf("the same move again revoked %v, %v", again, err)
			}
			if _, err := f.s.ResolveCredential(ctx, tok); err != nil {
				t.Errorf("a credential made after the move = %v, want live", err)
			}
		})
	}
}

// TestSetAgentSponsorClosesTheAgentsLinks: an AI administrator's invite links
// close with the move (issue #3416), a link into a private channel among
// them, each audited as the mover's; a link of the old sponsor's own stays,
// and the same move again closes nothing the agent made since.
func TestSetAgentSponsorClosesTheAgentsLinks(t *testing.T) {
	ctx := WithAdminDispatch(context.Background())
	f := newSponsorFixture(t)
	f.put(t, f.ownerA, schema.PermMakeMemberLinks, schema.PermManageMembers, schema.PermManageChannels)
	if _, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, f.agent.ID, f.owner2.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if f.admin.Visibility != schema.ChannelPrivate {
		t.Fatalf("setup: the channel is %s, want private", f.admin.Visibility)
	}
	link := func(maker int64) schema.CreateInviteResponseV2 {
		t.Helper()
		resp, err := f.s.CreateMemberLink(ctx, principalActor(maker), maker,
			schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, LandingChannels: []string{f.admin.Name}}, InviteOptions{}, now)
		if err != nil {
			t.Fatalf("link by %d: %v", maker, err)
		}
		return resp
	}
	works := func(inv schema.CreateInviteResponseV2) bool {
		t.Helper()
		_, err := f.s.PreviewMemberLink(ctx, HashInviteCode(inv.Code), now)
		if err != nil && !errors.Is(err, ErrInviteInvalid) {
			t.Fatal(err)
		}
		return err == nil
	}
	move := func() {
		t.Helper()
		if _, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, f.agent.ID, f.owner.ID); err != nil {
			t.Fatal(err)
		}
	}
	byAgent, bySponsor := link(f.agent.ID), link(f.owner2.ID)
	if !works(byAgent) || !works(bySponsor) {
		t.Fatal("setup: both links should work")
	}
	move()
	if works(byAgent) {
		t.Error("the agent's link still works after the move")
	}
	if !works(bySponsor) {
		t.Error("the old sponsor's own link was closed")
	}
	rows := auditRowsOf(t, f.s, AuditInviteClosed)
	if len(rows) != 1 || rows[0].Actor != f.ownerA || rows[0].Subject != inviteSubject(byAgent.Invite.ID) ||
		!strings.HasSuffix(rows[0].Detail, "reason="+InviteCloseSponsorChanged) {
		t.Errorf("invite_closed = %+v, want one for the agent's link by the owner", rows)
	}
	after := link(f.agent.ID)
	move()
	if !works(after) {
		t.Error("the same move again closed a link made since")
	}
}

// TestSetAgentSponsorOfPausedAgent: an agent paused for its lost sponsor has
// no live credential left, so moving it revokes and audits none a second
// time. Its hooks a disable only silences, so the move ends them, and
// enabling the agent brings no hook of the old sponsor's back (#3416).
func TestSetAgentSponsorOfPausedAgent(t *testing.T) {
	ctx := context.Background()
	f := newSponsorFixture(t)
	agent := f.agentOf(t, "mover", f.op.ID)
	live := f.access(t, agent.ID, map[string]string{"the old sponsor": principalActor(f.op.ID)})
	if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op.ID, RoleMember, nil); err != nil {
		t.Fatal(err)
	}
	before := len(auditRowsOf(t, f.s, "credential_revoked"))
	if _, revoked, err := f.s.SetAgentSponsorRevoking(ctx, f.ownerA, f.owner.ID, agent.ID, f.op2.ID); err != nil || len(revoked) != 0 {
		t.Fatalf("move = %v, %v; want no credential revoked", revoked, err)
	}
	if n := len(auditRowsOf(t, f.s, "credential_revoked")); n != before {
		t.Errorf("the move wrote %d more credential_revoked rows, want none", n-before)
	}
	rows := auditRowsOf(t, f.s, AuditAgentAccessRevoked)
	if len(rows) != 1 || rows[0].Detail != "credentials=0 hooks=1 reason=sponsor changed" {
		t.Errorf("agent_access_revoked = %+v, want one counting the hook", rows)
	}
	if !f.disabled(t, agent.ID) {
		t.Fatal("the move enabled the agent")
	}
	if _, err := f.s.EnablePrincipal(ctx, f.ownerA, agent.ID); err != nil {
		t.Fatal(err)
	}
	for what, ok := range live() {
		if ok {
			t.Errorf("%s works again once the agent is enabled", what)
		}
	}
}

// TestSetAgentSponsorRace: two owners move one agent at once. The writes
// serialize: both succeed, the stored sponsor is the later one's, and the
// trail is a chain, each row's from the sponsor the one before left.
func TestSetAgentSponsorRace(t *testing.T) {
	ctx := context.Background()
	f := newSponsorFixture(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []struct {
		actor   Principal
		sponsor int64
	}{{f.owner, f.op.ID}, {f.owner2, f.op2.ID}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.s.SetAgentSponsor(ctx, principalActor(c.actor.ID), c.actor.ID, f.agent.ID, c.sponsor)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	rows := auditRowsOf(t, f.s, schema.AuditActionAgentSponsorReassigned)
	if len(rows) != 2 {
		t.Fatalf("agent_sponsor_reassigned rows = %+v, want 2", rows)
	}
	// Audit rows list oldest first.
	first, second := rows[0].Detail, rows[1].Detail
	if !strings.HasPrefix(first, "from="+principalActor(f.owner.ID)+" ") {
		t.Errorf("first move %q does not start from the creator's sponsor", first)
	}
	firstTo := strings.TrimPrefix(first[strings.Index(first, " to="):], " to=")
	if !strings.HasPrefix(second, "from="+firstTo+" ") {
		t.Errorf("second move %q does not start where the first ended (%s)", second, firstTo)
	}
	if got := principalActor(f.sponsorOf(t, f.agent.ID)); !strings.HasSuffix(second, " to="+got) {
		t.Errorf("stored sponsor %s is not the last move's (%q)", got, second)
	}
}

// TestSponsorLossPausesAgents is rule 6: a disable, a hide or a demotion
// below operator pauses each of the sponsor's enabled agents in the same
// transaction, audited with the cause and noticed to every enabled owner;
// removing the owner mark from an operator, who may still sponsor, pauses
// nothing, and neither does any change to someone who sponsors nothing.
func TestSponsorLossPausesAgents(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name  string
		lose  func(f *sponsorFixture, sponsor Principal) error
		cause string // "" when nothing is paused
		// sponsorOwner makes the sponsor owner-2 instead of op2.
		sponsorOwner bool
	}{
		{"disabled", func(f *sponsorFixture, sp Principal) error {
			_, err := f.s.DisablePrincipal(ctx, f.ownerA, sp.ID)
			return err
		}, SponsorLostDisabled, false},
		{"hidden", func(f *sponsorFixture, sp Principal) error {
			_, err := f.s.HidePrincipal(ctx, f.ownerA, sp.ID, HideOptions{})
			return err
		}, SponsorLostHidden, false},
		{"demoted to member", func(f *sponsorFixture, sp Principal) error {
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, sp.ID, RoleMember, nil)
			return err
		}, SponsorLostDemoted, false},
		{"an owner demoted to member", func(f *sponsorFixture, sp Principal) error {
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, sp.ID, RoleMember, nil)
			return err
		}, SponsorLostDemoted, true},
		{"the owner mark removed, still an operator", func(f *sponsorFixture, sp Principal) error {
			no := false
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, sp.ID, RoleOperator, &no)
			return err
		}, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSponsorFixture(t)
			sponsor := f.op2
			if tt.sponsorOwner {
				sponsor = f.owner2
			}
			a1, a2 := f.agentOf(t, "a1", sponsor.ID), f.agentOf(t, "a2", sponsor.ID)
			other := f.agentOf(t, "other", f.op.ID)
			// An agent already disabled stays as it is, unpaused.
			off := f.agentOf(t, "off", sponsor.ID)
			if _, err := f.s.DisablePrincipal(ctx, f.ownerA, off.ID); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.s.CreateCredential(ctx, "system", a1.ID, "test", nil); err != nil {
				t.Fatal(err)
			}
			f.paused = nil
			if err := tt.lose(f, sponsor); err != nil {
				t.Fatal(err)
			}
			if f.disabled(t, other.ID) {
				t.Error("another sponsor's agent was paused")
			}
			pausedRows := auditRowsOf(t, f.s, schema.AuditActionAgentPausedSponsorLost)
			if tt.cause == "" {
				if f.disabled(t, a1.ID) || f.disabled(t, a2.ID) || len(pausedRows) != 0 || len(f.paused) != 0 {
					t.Errorf("an operator who may still sponsor paused agents: %+v %v", pausedRows, f.paused)
				}
				return
			}
			if !f.disabled(t, a1.ID) || !f.disabled(t, a2.ID) {
				t.Fatal("the sponsor's agents were not paused")
			}
			if n := len(f.paused); n != 1 || !slices.Equal(f.paused[0], []int64{a1.ID, a2.ID}) {
				t.Errorf("announced paused = %v, want [[%d %d]]", f.paused, a1.ID, a2.ID)
			}
			if creds, err := f.s.ListCredentials(ctx, a1.ID); err != nil {
				t.Fatal(err)
			} else {
				for _, c := range creds {
					if c.RevokedAt == nil {
						t.Errorf("credential %d of the paused agent is live", c.ID)
					}
				}
			}
			want := "sponsor=" + principalActor(sponsor.ID) + " cause=" + tt.cause
			var subjects []string
			for _, e := range pausedRows {
				subjects = append(subjects, e.Subject)
				if e.Detail != want || e.Actor != f.ownerA {
					t.Errorf("agent_paused_sponsor_lost = %+v, want by %s with %q", e, f.ownerA, want)
				}
			}
			slices.Sort(subjects)
			if !slices.Equal(subjects, []string{principalActor(a1.ID), principalActor(a2.ID)}) {
				t.Errorf("paused rows name %v", subjects)
			}
			// Every enabled owner is told, one notice per agent, naming it.
			owners := []Principal{f.owner}
			if !tt.sponsorOwner {
				owners = append(owners, f.owner2)
			}
			for _, o := range owners {
				notices, err := f.s.ListAccountNotices(ctx, o.ID)
				if err != nil {
					t.Fatal(err)
				}
				var names []string
				for _, n := range notices {
					if n.Kind == schema.AccountNoticeKindAgentPausedSponsorLost {
						if err := n.Validate(); err != nil {
							t.Errorf("notice %+v: %v", n, err)
						}
						names = append(names, n.AgentName)
					}
				}
				slices.Sort(names)
				if !slices.Equal(names, []string{"a1", "a2"}) {
					t.Errorf("owner %s's notices name %v, want a1 and a2", o.Name, names)
				}
			}
			for _, p := range []Principal{f.op, f.alice} {
				notices, err := f.s.ListAccountNotices(ctx, p.ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(notices) != 0 {
					t.Errorf("%s, not an owner, was told: %+v", p.Name, notices)
				}
			}
		})
	}
}

// TestReenableRestoresNothing is rule 8: re-enabling or re-promoting the
// sponsor leaves its agents paused; enabling a paused agent needs an
// eligible sponsor, from anyone, and an owner.
func TestReenableRestoresNothing(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// then runs after the sponsor (op2) was disabled and its agent
		// paused; it returns the enable's result.
		then func(f *sponsorFixture, agent Principal) error
		want error
	}{
		{"an owner enables it while the sponsor is disabled", func(f *sponsorFixture, a Principal) error {
			_, err := f.s.EnablePrincipal(ctx, f.ownerA, a.ID)
			return err
		}, ErrSponsorNotEligible},
		{"the sponsor is enabled again: the agent stays paused, an operator may not enable it", func(f *sponsorFixture, a Principal) error {
			if _, err := f.s.EnablePrincipal(ctx, f.ownerA, f.op2.ID); err != nil {
				return err
			}
			if !f.disabled(t, a.ID) {
				t.Error("enabling the sponsor enabled its agent")
			}
			_, err := f.s.EnablePrincipal(ctx, principalActor(f.op.ID), a.ID)
			return err
		}, ErrSponsorPauseOwnerOnly},
		{"the sponsor is enabled again and an owner enables the agent", func(f *sponsorFixture, a Principal) error {
			if _, err := f.s.EnablePrincipal(ctx, f.ownerA, f.op2.ID); err != nil {
				return err
			}
			_, err := f.s.EnablePrincipal(ctx, f.ownerA, a.ID)
			return err
		}, nil},
		{"an owner reassigns it and enables it", func(f *sponsorFixture, a Principal) error {
			if _, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, a.ID, f.op.ID); err != nil {
				return err
			}
			if !f.disabled(t, a.ID) {
				t.Error("reassigning enabled the agent")
			}
			_, err := f.s.EnablePrincipal(ctx, f.ownerA, a.ID)
			return err
		}, nil},
		{"the host enables it while the sponsor is disabled", func(f *sponsorFixture, a Principal) error {
			_, err := f.s.EnablePrincipal(ctx, "system", a.ID)
			return err
		}, ErrSponsorNotEligible},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSponsorFixture(t)
			a := f.agentOf(t, "a", f.op2.ID)
			if _, err := f.s.DisablePrincipal(ctx, f.ownerA, f.op2.ID); err != nil {
				t.Fatal(err)
			}
			err := tt.then(f, a)
			if !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
				t.Fatalf("enable = %v, want %v", err, tt.want)
			}
			if tt.want != nil {
				if !f.disabled(t, a.ID) {
					t.Error("a refused enable enabled the agent")
				}
				return
			}
			if f.disabled(t, a.ID) {
				t.Error("the agent is still disabled")
			}
			if _, paused, _, err := agentSponsorTx(ctx, f.s.db, a.ID); err != nil || paused {
				t.Errorf("pause mark after enable = %v, %v; want cleared", paused, err)
			}
		})
	}
	// An agent disabled by hand, whose sponsor may sponsor, is enabled by
	// any holder of manage_members, as before.
	t.Run("an agent disabled by hand", func(t *testing.T) {
		f := newSponsorFixture(t)
		a := f.agentOf(t, "a", f.op2.ID)
		if _, err := f.s.DisablePrincipal(ctx, f.ownerA, a.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.EnablePrincipal(ctx, principalActor(f.op.ID), a.ID); err != nil {
			t.Fatal(err)
		}
	})
}

// TestSponsorCheckedAtUse is rule 7: with the pause skipped (the store
// edited directly), an agent whose sponsor may not sponsor holds nothing:
// permittedTx's agent branch refuses its grant, and AgentManifestForAct says
// so; so does an agent with no sponsor row at all.
func TestSponsorCheckedAtUse(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		edit string // %[1]d is the sponsor's id, %[2]d the agent's
	}{
		{"demoted", `UPDATE principals SET role = 'member' WHERE id = %[1]d`},
		{"disabled", `UPDATE principals SET disabled_at = 1 WHERE id = %[1]d`},
		{"hidden", `UPDATE principals SET disabled_at = 1, hidden_at = 1 WHERE id = %[1]d`},
		{"no sponsor row", `DELETE FROM agent_sponsors WHERE agent_id = %[2]d`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSponsorFixture(t)
			if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, f.manifest(schema.PermManageMembers)); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, f.agent.ID, f.op2.ID); err != nil {
				t.Fatal(err)
			}
			door := WithAdminDispatch(ctx)
			if ok, err := permittedTx(door, f.s.db, f.agent.ID, schema.PermManageMembers); err != nil || !ok {
				t.Fatalf("before: the AI administrator holds manage_members = %v, %v; want true", ok, err)
			}
			if _, ok, err := f.s.AgentManifestForAct(ctx, f.agent.ID); err != nil || !ok {
				t.Fatalf("before: sponsor eligible at use = %v, %v; want true", ok, err)
			}
			if _, err := f.s.db.Exec(fmt.Sprintf(tt.edit, f.op2.ID, f.agent.ID)); err != nil {
				t.Fatal(err)
			}
			if ok, err := permittedTx(door, f.s.db, f.agent.ID, schema.PermManageMembers); err != nil || ok {
				t.Errorf("after: the AI administrator holds manage_members = %v, %v; want false", ok, err)
			}
			if ok, err := standingPermittedTx(ctx, f.s.db, f.agent.ID, schema.PermManageMembers); err != nil || ok {
				t.Errorf("after: its standing holds manage_members = %v, %v; want false", ok, err)
			}
			if m, ok, err := f.s.AgentManifestForAct(ctx, f.agent.ID); err != nil || ok || m.PrincipalID != 0 {
				t.Errorf("after: AgentManifestForAct = %+v, %v, %v; want no manifest and not eligible", m, ok, err)
			}
			if f.disabled(t, f.agent.ID) {
				t.Error("the edit paused the agent; the at-use check is what must refuse")
			}
		})
	}
}

// TestAgentSponsorsMigration is rule 4 on a database from before migration
// 82: each agent is sponsored by its manifest's last writer if that person
// may sponsor now, and by the lowest-id owner otherwise (a writer since
// disabled, a member writer, the host, no manifest, an AI administrator);
// one agent_sponsors_backfilled row lists the pairs; and no permission
// answer, manifest or agent-scope answer changes, and no agent is paused.
func TestAgentSponsorsMigration(t *testing.T) {
	ctx := context.Background()
	const v = agentSponsorsMigrationNumber
	path := filepath.Join(t.TempDir(), "conch.db")
	old := storeAtVersion(t, path, v-1)
	seed := []string{
		freezePeople,
		// 3, operator-2, is disabled after writing agent 21's manifest.
		`UPDATE principals SET disabled_at = 30 WHERE id = 3`,
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(20, 'agent', 'by-operator', 'by-operator', 'by-operator', 'member', 0, 1, 0, 20),
			(21, 'agent', 'by-disabled', 'by-disabled', 'by-disabled', 'member', 0, 1, 0, 21),
			(22, 'agent', 'by-host', 'by-host', 'by-host', 'member', 0, 1, 0, 22),
			(23, 'agent', 'ai-admin', 'ai-admin', 'ai-admin', 'member', 0, 1, 0, 23),
			(24, 'agent', 'no-manifest', 'no-manifest', 'no-manifest', 'member', 0, 1, 0, 24),
			(25, 'agent', 'by-member', 'by-member', 'by-member', 'member', 0, 1, 0, 25)`,
		`INSERT INTO channels (id, name, name_key, name_skel, created_at) VALUES (1, 'ops', 'ops', 'ops', 1)`,
		// operator-1, agent 20's sponsor, is an ordinary member of ops, so
		// agent 20's grant there is within its ceiling (issue #3150) and
		// the manifest at use is the one stored.
		`INSERT INTO channel_members (channel_id, principal_id, created_at, via) VALUES (1, 2, 1, 'added')`,
		`INSERT INTO agent_manifests (principal_id, display_name, tier, capabilities, channels, rate_limits, permissions, admin, created_at, updated_at) VALUES
			(20, 'a', 'A', '["messages.read"]', '[{"channel_id":1,"permissions":["read"]}]', '[]', '[]', '', 20, 20),
			(21, 'b', 'A', '["messages.read"]', '[]', '[]', '[]', '', 21, 21),
			(22, 'c', 'A', '["messages.read"]', '[]', '[]', '[]', '', 22, 22),
			(23, 'd', 'A', '["messages.read","admin.act"]', '[]', '[]', '["manage_members","manage_channels"]', '{"approval_channel_id":1}', 23, 23),
			(25, 'e', 'A', '["messages.read"]', '[]', '[]', '[]', '', 25, 25)`,
		`INSERT INTO audit_events (actor, action, subject, detail, created_at) VALUES
			('principal:1', 'manifest_created', 'principal:20', '', 20),
			('principal:2', 'manifest_replaced', 'principal:20', '', 21),
			('principal:2', 'principal_disabled', 'principal:20', '', 22),
			('principal:3', 'manifest_created', 'principal:21', '', 21),
			('system', 'manifest_created', 'principal:22', '', 22),
			('principal:2', 'manifest_created', 'principal:23', '', 23),
			('principal:4', 'manifest_created', 'principal:25', '', 25)`,
	}
	for _, stmt := range seed {
		if _, err := old.db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	ids := []int64{1, 2, 3, 4, 5, 6, 7, 8, 20, 21, 22, 23, 24, 25}
	before := readPermissionAnswers(t, old, ids)
	advanceStore(t, old, v)
	after := readPermissionAnswers(t, old, ids)
	for k, want := range before.held {
		if after.held[k] != want {
			t.Errorf("%s: %v before the migration, %v after", k, want, after.held[k])
		}
	}
	for _, id := range ids[8:] {
		if ok, err := agentSponsorEligibleTx(ctx, old.db, id); err != nil || !ok {
			t.Errorf("agent %d's sponsor eligible at use = %v, %v; want true", id, ok, err)
		}
		m, ok, err := old.AgentManifestForAct(ctx, id)
		wantM, wantErr := old.AgentManifestByPrincipal(ctx, id)
		if fmt.Sprint(err) != fmt.Sprint(wantErr) || (wantErr == nil && (!ok || !reflect.DeepEqual(m, wantM))) {
			t.Errorf("agent %d at use = %+v, %v, %v; want %+v, %v", id, m, ok, err, wantM, wantErr)
		}
		if p, err := old.PrincipalByID(ctx, id); err != nil || p.DisabledAt != nil {
			t.Errorf("agent %d disabled by the migration (%v)", id, err)
		}
	}
	want := map[int64]int64{20: 2, 21: 1, 22: 1, 23: 1, 24: 1, 25: 1}
	var pairs []string
	for _, id := range ids[8:] {
		got, found, err := old.AgentSponsor(ctx, id)
		if err != nil || !found || got != want[id] {
			t.Errorf("agent %d sponsor = %d, %v, %v; want %d", id, got, found, err, want[id])
		}
		pairs = append(pairs, principalActor(id)+"="+principalActor(want[id]))
	}
	rows := auditRowsOf(t, old, schema.AuditActionAgentSponsorsBackfilled)
	if len(rows) != 1 || rows[0].Detail != "sponsors="+strings.Join(pairs, ",") || rows[0].Actor != migrationActor || rows[0].Subject != "server" {
		t.Errorf("agent_sponsors_backfilled = %+v, want one listing %v", rows, pairs)
	}
	if n := len(auditRowsOf(t, old, schema.AuditActionAgentPausedSponsorLost)); n != 0 {
		t.Errorf("the migration paused %d agents", n)
	}
	// The principal list carries each agent's sponsor and no person's.
	list, err := old.ListPrincipals(ctx, PrincipalFilter{Limit: 100}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		switch {
		case p.Kind == schema.PrincipalAgent && (p.SponsorID == nil || *p.SponsorID != want[p.ID]):
			t.Errorf("listed agent %d sponsor_id = %v, want %d", p.ID, p.SponsorID, want[p.ID])
		case p.Kind == schema.PrincipalHuman && p.SponsorID != nil:
			t.Errorf("listed person %d has sponsor_id %d", p.ID, *p.SponsorID)
		}
	}
}

// TestAgentSponsorsMigrationEdges: a server with no agent writes no row; one
// with agents and no owner leaves them without a sponsor, listed "none", and
// refused at use until an owner reassigns them.
func TestAgentSponsorsMigrationEdges(t *testing.T) {
	ctx := context.Background()
	const v = agentSponsorsMigrationNumber
	t.Run("no agent", func(t *testing.T) {
		s := storeAtVersion(t, filepath.Join(t.TempDir(), "conch.db"), v-1)
		if _, err := s.db.Exec(freezePeople); err != nil {
			t.Fatal(err)
		}
		advanceStore(t, s, v)
		if rows := auditRowsOf(t, s, schema.AuditActionAgentSponsorsBackfilled); len(rows) != 0 {
			t.Errorf("rows = %+v, want none", rows)
		}
	})
	t.Run("no owner", func(t *testing.T) {
		s := storeAtVersion(t, filepath.Join(t.TempDir(), "conch.db"), v-1)
		for _, stmt := range []string{
			`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, created_at) VALUES
				(1, 'human', 'op', 'op', 'op', 'operator', 0, 1),
				(2, 'agent', 'bot', 'bot', 'bot', 'member', 0, 2)`,
		} {
			if _, err := s.db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		advanceStore(t, s, v)
		if _, found, err := s.AgentSponsor(ctx, 2); err != nil || found {
			t.Errorf("sponsor row = %v, %v; want none", found, err)
		}
		rows := auditRowsOf(t, s, schema.AuditActionAgentSponsorsBackfilled)
		if len(rows) != 1 || rows[0].Detail != "sponsors=principal:2=none" {
			t.Errorf("rows = %+v", rows)
		}
		if ok, err := agentSponsorEligibleTx(ctx, s.db, 2); err != nil || ok {
			t.Errorf("an agent with no sponsor at use = %v, %v; want refused", ok, err)
		}
	})
}

// seedSponsorOwner bootstraps an owner into s, so the host's agents have a
// sponsor (issue #3148).
func seedSponsorOwner(t *testing.T, s *Store) Principal {
	t.Helper()
	p, _, _, err := s.BootstrapOperator(context.Background(), "root")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// heldBeforeSponsors is permittedTx as it stood before migration 82, on a
// database that has no agent_sponsors table: an agent holds what its
// manifest grants, under the door, whoever sponsors it. readPermissionAnswers
// reads a database from before 82 with it, so the migration tests compare
// the answers before with the answers after.
func heldBeforeSponsors(ctx context.Context, s *Store, id int64, perm schema.Permission) (bool, error) {
	p, found, err := queryPrincipal(ctx, s.db, id)
	if err != nil || !found {
		return false, err
	}
	if p.Kind == PrincipalAgent && adminDispatched(ctx) {
		m, err := agentManifestTx(ctx, s.db, id)
		switch {
		case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
		case err != nil:
			return false, err
		default:
			for _, held := range m.Permissions {
				if m.HoldsPermission(held) {
					p.agentGrant |= agentGrantBit(held)
				}
			}
		}
	}
	d, err := readPermissionDocTx(ctx, s.db)
	if err != nil {
		return false, err
	}
	return principalHolds(p, d, perm), nil
}

// TestAgentMayActTx is the in-transaction at-use check (the security review
// of #3148, S1): a person passes; an agent passes while its sponsor may
// sponsor and it is enabled, and is refused with the cause otherwise. A
// channel post by a refused agent stores nothing.
func TestAgentMayActTx(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		setup   []string // SQL, %[1]d the agent, %[2]d its sponsor
		subject func(f *sponsorFixture) int64
		want    error
	}{
		{"a person", nil, func(f *sponsorFixture) int64 { return f.alice.ID }, nil},
		{"an unknown id", nil, func(*sponsorFixture) int64 { return 9999 }, nil},
		{"an agent with an eligible sponsor", nil, func(f *sponsorFixture) int64 { return f.agent.ID }, nil},
		{"an agent whose sponsor was demoted", []string{"UPDATE principals SET role = 'member', owner = 0 WHERE id = %[2]d"},
			func(f *sponsorFixture) int64 { return f.agent.ID }, ErrAgentSponsorIneligible},
		// Refused at the gate, never let through to a write (see
		// agentMayActTx); TestNoAgentWithoutSponsor pins the gate's half.
		{"an agent with no sponsor row", []string{"DELETE FROM agent_sponsors WHERE agent_id = %[1]d"},
			func(f *sponsorFixture) int64 { return f.agent.ID }, nil},
		{"a disabled agent", []string{"UPDATE principals SET disabled_at = 1 WHERE id = %[1]d"},
			func(f *sponsorFixture) int64 { return f.agent.ID }, ErrAgentDisabled},
		{"a disabled agent whose sponsor was lost", []string{"UPDATE principals SET disabled_at = 1 WHERE id IN (%[1]d, %[2]d)"},
			func(f *sponsorFixture) int64 { return f.agent.ID }, ErrAgentSponsorIneligible},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newSponsorFixture(t)
			sponsor, found, err := f.s.AgentSponsor(ctx, f.agent.ID)
			if err != nil || !found {
				t.Fatalf("fixture sponsor = %v, %v", found, err)
			}
			for _, stmt := range tt.setup {
				if _, err := f.s.db.Exec(fmt.Sprintf(stmt, f.agent.ID, sponsor)); err != nil {
					t.Fatal(err)
				}
			}
			err = agentMayActTx(ctx, f.s.db, tt.subject(f))
			if !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
				t.Fatalf("agentMayActTx = %v, want %v", err, tt.want)
			}
			if tt.want != nil && !errors.Is(err, ErrAgentMayNotAct) {
				t.Errorf("%v does not match ErrAgentMayNotAct", err)
			}
			if tt.want == nil || tt.subject(f) != f.agent.ID {
				return
			}
			if _, err := f.s.AddChannelMember(ctx, "system", f.admin.ID, f.agent.ID, 0); err != nil && !errors.Is(err, ErrDuplicate) {
				t.Logf("add member: %v", err)
			}
			var before, after int
			_ = f.s.db.QueryRow("SELECT COUNT(*) FROM messages WHERE author_id = ?", f.agent.ID).Scan(&before)
			if _, err := f.s.InsertMessage(ctx, f.admin.ID, f.agent.ID, "after the gate"); !errors.Is(err, tt.want) {
				t.Errorf("InsertMessage = %v, want %v", err, tt.want)
			}
			_ = f.s.db.QueryRow("SELECT COUNT(*) FROM messages WHERE author_id = ?", f.agent.ID).Scan(&after)
			if after != before {
				t.Errorf("the refused post stored %d messages", after-before)
			}
		})
	}
}
