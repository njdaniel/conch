package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The agent grant ceiling in the store (Permissions V2 B5f, issue #3150): an
// agent's grants never exceed what its sponsor could do now, checked at
// write, at use and on every change.

// ceilingFixture is sponsorFixture with the channels the ceiling reads: c,
// public, made by op (an ordinary member, its creator); d, made by op as
// well; standing, made by owner2, where op was added by no principal
// (operator_standing); and outside, which op is not in.
type ceilingFixture struct {
	*sponsorFixture
	c, d, standing, outside Channel
}

func newCeilingFixture(t *testing.T) *ceilingFixture {
	t.Helper()
	ctx := context.Background()
	f := &ceilingFixture{sponsorFixture: newSponsorFixture(t)}
	mk := func(creator int64, name string, v schema.ChannelVisibility) Channel {
		t.Helper()
		ch, err := f.s.CreateChannelV1(ctx, ChannelCreate{CallerID: creator, Name: name, Visibility: v, Attempts: 30}, time.Now())
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return ch
	}
	f.c = mk(f.op.ID, "c", schema.ChannelPublic)
	f.d = mk(f.op.ID, "d", schema.ChannelPrivate)
	f.standing = mk(f.owner2.ID, "standing", schema.ChannelPrivate)
	f.outside = mk(f.owner2.ID, "outside", schema.ChannelPrivate)
	if _, err := f.s.AddChannelMember(ctx, "system", f.standing.ID, f.op.ID, 0); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *ceilingFixture) via(t *testing.T, channelID, principalID int64) schema.ChannelMembershipVia {
	t.Helper()
	var via schema.ChannelMembershipVia
	if err := f.s.db.QueryRow("SELECT via FROM channel_members WHERE channel_id = ? AND principal_id = ?", channelID, principalID).Scan(&via); err != nil {
		t.Fatalf("via of %d in %d: %v", principalID, channelID, err)
	}
	return via
}

func grantReq(channels ...schema.ChannelGrant) schema.PutAgentManifestRequestV1 {
	return schema.PutAgentManifestRequestV1{
		DisplayName:  "bot",
		Tier:         schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost},
		Channels:     channels,
	}
}

func rw(channelID int64) schema.ChannelGrant {
	return schema.ChannelGrant{ChannelID: channelID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}}
}

// TestSponsorCeilingTable is the ceiling table, each element kind (a channel
// read, a channel post, a catalog permission) for each sponsor (an owner, an
// operator who is an ordinary member, one in by operator standing, one not
// a member, one whose cell is off) at each moment: at write (refused
// delegation_exceeds_sponsor or stored), at use (the manifest the agent may
// use, permittedTx under the door) and on change (agent_grant_suspended
// written in the reassignment's transaction).
func TestSponsorCeilingTable(t *testing.T) {
	ctx := context.Background()
	type sponsorCase struct {
		name string
		// pick returns the sponsor and the channel of the channel rows.
		pick func(t *testing.T, f *ceilingFixture) (Principal, Channel)
		// channelOver and permOver: is that element above the ceiling.
		channelOver, permOver bool
		reason                schema.SuspendedGrantReason
	}
	cellOff := func(t *testing.T, f *ceilingFixture) {
		t.Helper()
		doc, err := f.s.Permissions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.PutPermissions(ctx, f.ownerA, f.owner.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision,
			Changes: []schema.PermissionChangeV1{{Permission: schema.PermManageChannels, Role: schema.PermissionRoleOperator, Granted: false}}}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	sponsors := []sponsorCase{
		{"owner", func(_ *testing.T, f *ceilingFixture) (Principal, Channel) { return f.owner2, f.outside }, false, false, ""},
		{"operator, ordinary member", func(_ *testing.T, f *ceilingFixture) (Principal, Channel) { return f.op, f.c }, false, false, ""},
		{"operator, by operator standing", func(_ *testing.T, f *ceilingFixture) (Principal, Channel) { return f.op, f.standing }, true, false,
			schema.SuspendedGrantSponsorMembershipByOperatorStanding},
		{"operator, not a member", func(_ *testing.T, f *ceilingFixture) (Principal, Channel) { return f.op, f.outside }, true, false,
			schema.SuspendedGrantSponsorNotMember},
		{"operator, cell off", func(t *testing.T, f *ceilingFixture) (Principal, Channel) { cellOff(t, f); return f.op, f.c }, false, true,
			schema.SuspendedGrantSponsorLacksPermission},
	}
	type element struct {
		name string
		// req is the manifest asking for the element; the approval channel
		// of a permission's row is c, where op is an ordinary member.
		req   func(f *ceilingFixture, ch Channel) schema.PutAgentManifestRequestV1
		grant func(f *ceilingFixture, ch Channel) schema.SuspendedGrantV1
		perm  bool
	}
	elements := []element{
		{"channel read", func(_ *ceilingFixture, ch Channel) schema.PutAgentManifestRequestV1 {
			return grantReq(schema.ChannelGrant{ChannelID: ch.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
		}, func(_ *ceilingFixture, ch Channel) schema.SuspendedGrantV1 {
			return schema.SuspendedGrantV1{ChannelID: ch.ID, ChannelPermission: schema.ChannelPermissionRead}
		}, false},
		{"channel post", func(_ *ceilingFixture, ch Channel) schema.PutAgentManifestRequestV1 {
			return grantReq(schema.ChannelGrant{ChannelID: ch.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionPost}})
		}, func(_ *ceilingFixture, ch Channel) schema.SuspendedGrantV1 {
			return schema.SuspendedGrantV1{ChannelID: ch.ID, ChannelPermission: schema.ChannelPermissionPost}
		}, false},
		{"permission", func(f *ceilingFixture, _ Channel) schema.PutAgentManifestRequestV1 {
			req := grantReq(schema.ChannelGrant{ChannelID: f.c.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
			req.Capabilities = append(req.Capabilities, schema.CapabilityAdminAct)
			req.Permissions = []schema.Permission{schema.PermManageChannels}
			req.Admin = &schema.AgentAdminV1{ApprovalChannelID: f.c.ID}
			return req
		}, func(_ *ceilingFixture, _ Channel) schema.SuspendedGrantV1 {
			return schema.SuspendedGrantV1{Permission: schema.PermManageChannels}
		}, true},
	}
	for _, sc := range sponsors {
		for _, el := range elements {
			over := sc.channelOver
			if el.perm {
				over = sc.permOver
			}
			t.Run(sc.name+"/"+el.name+"/write", func(t *testing.T) {
				f := newCeilingFixture(t)
				sponsor, ch := sc.pick(t, f)
				agent := f.agentOf(t, "bot", sponsor.ID)
				// The sponsor writes a channel grant; only an owner writes
				// a permission.
				writer := principalActor(sponsor.ID)
				if el.perm {
					writer = f.ownerA
				}
				_, _, err := f.s.PutAgentManifest(ctx, writer, agent.ID, el.req(f, ch))
				// Within the ceiling, a sponsor who is not an owner is held
				// for approval (issue #3151): this server names no
				// agent-scope approval channel, so the write is refused
				// requests-off, after the ceiling let it through.
				current, perr := f.s.PrincipalByID(ctx, sponsor.ID)
				if perr != nil {
					t.Fatal(perr)
				}
				if !over && writer != f.ownerA && !current.IsOwner() {
					if !errors.Is(err, ErrAgentScopeRequestsOff) {
						t.Fatalf("err = %v, want the held write refused requests-off", err)
					}
					return
				}
				var exceeds *DelegationExceedsSponsorError
				switch {
				case over && !errors.As(err, &exceeds):
					t.Fatalf("err = %v, want DelegationExceedsSponsorError", err)
				case over:
					want := el.grant(f, ch)
					if exceeds.Grant != want {
						t.Errorf("refusal names %+v, want %+v", exceeds.Grant, want)
					}
					if _, err := f.s.AgentManifestByPrincipal(ctx, agent.ID); !errors.Is(err, ErrNotFound) {
						t.Errorf("a manifest was stored (%v)", err)
					}
				case err != nil:
					t.Fatalf("err = %v, want stored", err)
				}
			})
			t.Run(sc.name+"/"+el.name+"/use and change", func(t *testing.T) {
				f := newCeilingFixture(t)
				sponsor, ch := sc.pick(t, f)
				// Written within the ceiling (owner-sponsored), then moved
				// to the sponsor under test: the move is the change.
				agent := f.agentOf(t, "bot", f.owner.ID)
				if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, agent.ID, el.req(f, ch)); err != nil {
					t.Fatal(err)
				}
				before := len(auditRowsOf(t, f.s, schema.AuditActionAgentGrantSuspended))
				if _, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, agent.ID, sponsor.ID); err != nil {
					t.Fatal(err)
				}
				grant := el.grant(f, ch)
				// At use: the manifest the gate reads.
				m, suspended, ok, err := f.s.AgentManifestForActCeiling(ctx, agent.ID)
				if err != nil || !ok {
					t.Fatalf("at use = %v, %v", ok, err)
				}
				held := m.AllowsChannel(grant.ChannelID, grant.ChannelPermission)
				if el.perm {
					held = slices.Contains(m.Permissions, grant.Permission)
					dispatched, err := permittedTx(WithAdminDispatch(ctx), f.s.db, agent.ID, grant.Permission)
					if err != nil || dispatched == over {
						t.Errorf("permittedTx under the door = %v, %v; want %v", dispatched, err, !over)
					}
				}
				if held == over {
					t.Errorf("at use the agent holds the element = %v, want %v (suspended %+v)", held, !over, suspended)
				}
				wantList := []schema.SuspendedGrantV1(nil)
				if over {
					g := grant
					g.Reason = sc.reason
					wantList = []schema.SuspendedGrantV1{g}
				}
				if !reflect.DeepEqual(suspended, wantList) {
					t.Errorf("suspended = %+v, want %+v", suspended, wantList)
				}
				// On change: one row, in the move's transaction.
				rows := auditRowsOf(t, f.s, schema.AuditActionAgentGrantSuspended)[before:]
				if over != (len(rows) == 1) || len(rows) > 1 {
					t.Fatalf("agent_grant_suspended rows %+v, want %v", rows, over)
				}
				if over {
					want := "grant=" + suspensionKey(grant) + " reason=" + string(sc.reason) + " sponsor=" + principalActor(sponsor.ID)
					if rows[0].Detail != want || rows[0].Subject != principalActor(agent.ID) {
						t.Errorf("row = %+v, want detail %q", rows[0], want)
					}
				}
			})
		}
	}
}

// TestSuspendedGrantAloneAndRestored: the sponsor's removal from c suspends
// the agent's grants there and nothing else, audited and noticed to every
// enabled owner and the sponsor in the removal's transaction; the sponsor
// joining c again restores them, audited; a standing re-add would not.
func TestSuspendedGrantAloneAndRestored(t *testing.T) {
	ctx := context.Background()
	f := newCeilingFixture(t)
	agent := f.agentOf(t, "bot", f.op.ID)
	// The host writes the grant: a sponsor's own widening is held for
	// approval since issue #3151, and this test is about the ceiling.
	if _, _, err := f.s.PutAgentManifest(ctx, "system", agent.ID, grantReq(rw(f.c.ID), rw(f.d.ID))); err != nil {
		t.Fatal(err)
	}
	if v := f.via(t, f.c.ID, f.op.ID); v != schema.ChannelMembershipViaAdded {
		t.Fatalf("the creator's via = %s", v)
	}
	if _, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID); err != nil {
		t.Fatal(err)
	}
	m, ok, err := f.s.AgentManifestForAct(ctx, agent.ID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if m.AllowsChannel(f.c.ID, schema.ChannelPermissionRead) || m.AllowsChannel(f.c.ID, schema.ChannelPermissionPost) {
		t.Error("the grants in c work after the sponsor left it")
	}
	if !m.AllowsChannel(f.d.ID, schema.ChannelPermissionRead) || !m.AllowsChannel(f.d.ID, schema.ChannelPermissionPost) {
		t.Error("the grants in d were suspended with c's")
	}
	if rows := auditRowsOf(t, f.s, schema.AuditActionAgentGrantSuspended); len(rows) != 2 {
		t.Errorf("suspended rows = %+v, want c's read and post", rows)
	}
	for _, who := range []Principal{f.owner, f.owner2, f.op} {
		notices, err := f.s.ListAccountNotices(ctx, who.ID)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, x := range notices {
			if x.Kind == schema.AccountNoticeKindAgentGrantsOverCeiling && x.AgentName == agent.Name {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s has %d over-ceiling notices, want 1", who.Name, n)
		}
	}
	if notices, _ := f.s.ListAccountNotices(ctx, f.op2.ID); len(notices) != 0 {
		t.Errorf("an operator who is neither owner nor sponsor was told: %+v", notices)
	}
	// A standing re-add does not count.
	if _, err := f.s.AddChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, 0); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := f.s.AgentManifestForAct(ctx, agent.ID); m.AllowsChannel(f.c.ID, schema.ChannelPermissionPost) {
		t.Error("a re-add on standing restored the grant")
	}
	if rows := auditRowsOf(t, f.s, schema.AuditActionAgentGrantRestored); len(rows) != 0 {
		t.Errorf("restored rows after a standing re-add: %+v", rows)
	}
	if _, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID); err != nil {
		t.Fatal(err)
	}
	// The sponsor joins the public channel itself: ordinary, restored.
	if _, err := f.s.JoinChannel(ctx, f.c.ID, f.op.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := f.s.AgentManifestForAct(ctx, agent.ID); !m.AllowsChannel(f.c.ID, schema.ChannelPermissionPost) {
		t.Error("the sponsor's own join did not restore the grant")
	}
	if rows := auditRowsOf(t, f.s, schema.AuditActionAgentGrantRestored); len(rows) != 2 {
		t.Errorf("restored rows = %+v, want c's read and post", rows)
	}
	// A narrowing write drops a suspended grant for good: no restored row.
	if _, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), agent.ID, grantReq(rw(f.d.ID))); err != nil {
		t.Fatalf("narrowing write: %v", err)
	}
	if rows := auditRowsOf(t, f.s, schema.AuditActionAgentGrantRestored); len(rows) != 2 {
		t.Errorf("a dropped grant was audited restored: %+v", rows)
	}
	if list, err := f.s.AgentSuspendedGrants(ctx, agent.ID); err != nil || len(list) != 0 {
		t.Errorf("suspended after the narrowing write = %+v, %v", list, err)
	}
}

// TestCeilingAtUseInTheWriteTransaction: a channel write by an agent whose
// sponsor is no longer in the channel is refused inside its own
// transaction (ErrAgentOverCeiling, matching ErrAgentMayNotAct), whatever
// the gate read; its post in d lands.
func TestCeilingAtUseInTheWriteTransaction(t *testing.T) {
	ctx := context.Background()
	f := newCeilingFixture(t)
	agent := f.agentOf(t, "bot", f.op.ID)
	for _, ch := range []Channel{f.c, f.d} {
		if _, err := f.s.AddChannelMember(ctx, "system", ch.ID, agent.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := f.s.PutAgentManifest(ctx, "system", agent.ID, grantReq(rw(f.c.ID), rw(f.d.ID))); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessageV1(ctx, f.c.ID, agent.ID, "before", nil, PostingAuthenticated); err != nil {
		t.Fatalf("post before = %v", err)
	}
	if _, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID); err != nil {
		t.Fatal(err)
	}
	_, err := f.s.InsertMessageV1(ctx, f.c.ID, agent.ID, "after", nil, PostingAuthenticated)
	if !errors.Is(err, ErrAgentOverCeiling) || !errors.Is(err, ErrAgentMayNotAct) {
		t.Fatalf("post after = %v, want ErrAgentOverCeiling", err)
	}
	if _, err := f.s.InsertMessageV1(ctx, f.d.ID, agent.ID, "elsewhere", nil, PostingAuthenticated); err != nil {
		t.Errorf("post in d = %v, want stored", err)
	}
	// A person is not held to anyone's ceiling.
	if err := agentMayActInChannelTx(ctx, f.s.db, f.alice.ID, f.c.ID); err != nil {
		t.Errorf("a person = %v", err)
	}
}

// TestCeilingRace: the sponsor's removal from c races the agent's posts
// there. Each post is refused, or commits before the removal does; none
// commits after it. Commit order is read from a sequence the test's own
// triggers write inside each writing transaction (SQLite serializes
// writers, so the sequence is commit order), never from created_at: both
// writes take their timestamp before BEGIN IMMEDIATE, so a post stamped
// later than the removal may still, correctly, commit first.
func TestCeilingRace(t *testing.T) {
	ctx := context.Background()
	for round := 0; round < 10; round++ {
		f := newCeilingFixture(t)
		agent := f.agentOf(t, "bot", f.op.ID)
		if _, err := f.s.AddChannelMember(ctx, "system", f.c.ID, agent.ID, 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.s.PutAgentManifest(ctx, "system", agent.ID, grantReq(rw(f.c.ID))); err != nil {
			t.Fatal(err)
		}
		for _, stmt := range []string{
			"CREATE TABLE test_commit_seq (seq INTEGER PRIMARY KEY AUTOINCREMENT, what TEXT NOT NULL, ref INTEGER NOT NULL)",
			fmt.Sprintf(`CREATE TRIGGER test_seq_message AFTER INSERT ON messages WHEN NEW.channel_id = %d
				BEGIN INSERT INTO test_commit_seq (what, ref) VALUES ('message', NEW.id); END`, f.c.ID),
			fmt.Sprintf(`CREATE TRIGGER test_seq_removed AFTER DELETE ON channel_members WHEN OLD.channel_id = %d AND OLD.principal_id = %d
				BEGIN INSERT INTO test_commit_seq (what, ref) VALUES ('removed', OLD.principal_id); END`, f.c.ID, f.op.ID),
		} {
			if _, err := f.s.db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		landed := map[int64]bool{}
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				msg, err := f.s.InsertMessageV1(ctx, f.c.ID, agent.ID, "race", nil, PostingAuthenticated)
				switch {
				case err == nil:
					mu.Lock()
					landed[msg.ID] = true
					mu.Unlock()
				case !errors.Is(err, ErrAgentOverCeiling):
					t.Errorf("post = %v", err)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		if _, err := f.s.InsertMessageV1(ctx, f.c.ID, agent.ID, "late", nil, PostingAuthenticated); !errors.Is(err, ErrAgentOverCeiling) {
			t.Fatalf("post after the race = %v", err)
		}
		rows, err := f.s.db.Query("SELECT what, ref FROM test_commit_seq ORDER BY seq")
		if err != nil {
			t.Fatal(err)
		}
		removed := false
		var order []string
		seen := map[int64]bool{}
		for rows.Next() {
			var what string
			var ref int64
			if err := rows.Scan(&what, &ref); err != nil {
				t.Fatal(err)
			}
			order = append(order, fmt.Sprintf("%s:%d", what, ref))
			switch {
			case what == "removed":
				removed = true
			case removed:
				t.Errorf("message %d committed after the removal (commit order %v)", ref, order)
			default:
				seen[ref] = true
			}
		}
		_ = rows.Close()
		if !removed {
			t.Fatal("the removal was never recorded")
		}
		if !reflect.DeepEqual(seen, landed) {
			t.Errorf("messages committed before the removal %v, posts that answered stored %v", seen, landed)
		}
	}
}

// TestNarrowDelegation pins 03 §5.3 item 5: what a writer may delegate, and
// the refusals of re-delegation and of standing from being a sponsor.
func TestNarrowDelegation(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		do   func(t *testing.T, f *ceilingFixture, agent Principal) error
		want func(err error) bool
	}{
		{"a sponsor writes Permissions", func(_ *testing.T, f *ceilingFixture, a Principal) error {
			req := grantReq(rw(f.c.ID))
			req.Permissions = []schema.Permission{schema.PermManageChannels}
			req.Admin = &schema.AgentAdminV1{ApprovalChannelID: f.c.ID}
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), a.ID, req)
			return err
		}, func(err error) bool { return errors.Is(err, ErrNotOwner) }},
		{"a sponsor delegates admin.act", func(_ *testing.T, f *ceilingFixture, a Principal) error {
			req := grantReq(rw(f.c.ID))
			req.Capabilities = append(req.Capabilities, schema.CapabilityAdminAct)
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), a.ID, req)
			var e *DelegationExceedsSponsorError
			if errors.As(err, &e) && e.Grant.Capability != schema.CapabilityAdminAct {
				return errors.New("names " + e.Element())
			}
			return err
		}, isExceeds},
		{"a sponsor grants a channel it is not in", func(_ *testing.T, f *ceilingFixture, a Principal) error {
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), a.ID, grantReq(rw(f.outside.ID)))
			return err
		}, isExceeds},
		{"a sponsor grants a channel it did join by operator standing", func(t *testing.T, f *ceilingFixture, a Principal) error {
			if v := f.via(t, f.standing.ID, f.op.ID); v != schema.ChannelMembershipViaOperatorStanding {
				t.Fatalf("via = %s", v)
			}
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), a.ID, grantReq(rw(f.standing.ID)))
			return err
		}, isExceeds},
		{"a sponsor grants a channel that does not exist: answered as one it is not in", func(_ *testing.T, f *ceilingFixture, a Principal) error {
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), a.ID, grantReq(rw(987654)))
			return err
		}, isExceeds},
		{"an owner is held to the sponsor's ceiling too", func(_ *testing.T, f *ceilingFixture, a Principal) error {
			_, _, err := f.s.PutAgentManifest(ctx, f.ownerA, a.ID, grantReq(rw(f.outside.ID)))
			return err
		}, isExceeds},
		{"another operator widens", func(_ *testing.T, f *ceilingFixture, a Principal) error {
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op2.ID), a.ID, grantReq(rw(f.c.ID)))
			return err
		}, func(err error) bool { return errors.Is(err, ErrManifestWidenNotPermitted) }},
		{"another operator narrows", func(t *testing.T, f *ceilingFixture, a Principal) error {
			if _, _, err := f.s.PutAgentManifest(ctx, "system", a.ID, grantReq(rw(f.c.ID), rw(f.d.ID))); err != nil {
				t.Fatal(err)
			}
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op2.ID), a.ID, grantReq(rw(f.c.ID)))
			return err
		}, func(err error) bool { return err == nil }},
		{"another operator loosens a rate limit", func(t *testing.T, f *ceilingFixture, a Principal) error {
			req := grantReq(rw(f.c.ID))
			req.RateLimits = []schema.RateLimit{{Capability: schema.CapabilityMessagesPost, Max: 5, WindowSeconds: 60}}
			if _, _, err := f.s.PutAgentManifest(ctx, "system", a.ID, req); err != nil {
				t.Fatal(err)
			}
			req.RateLimits[0].Max = 6
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op2.ID), a.ID, req)
			return err
		}, func(err error) bool { return errors.Is(err, ErrManifestWidenNotPermitted) }},
		{"the agent writes its own manifest (an act-as credential for it)", func(_ *testing.T, f *ceilingFixture, a Principal) error {
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(a.ID), a.ID, grantReq(rw(f.c.ID)))
			return err
		}, func(err error) bool {
			return errors.Is(err, ErrManifestActorNotHuman) || errors.Is(err, ErrPermissionDenied)
		}},
		{"the agent grants to another agent", func(t *testing.T, f *ceilingFixture, a Principal) error {
			other := f.agentOf(t, "other", f.op.ID)
			_, _, err := f.s.PutAgentManifest(ctx, principalActor(a.ID), other.ID, grantReq(rw(f.c.ID)))
			return err
		}, func(err error) bool {
			return errors.Is(err, ErrManifestActorNotHuman) || errors.Is(err, ErrPermissionDenied)
		}},
		{"the agent creates an agent", func(_ *testing.T, f *ceilingFixture, a Principal) error {
			_, err := f.s.CreatePrincipalAs(ctx, principalActor(a.ID), PrincipalAgent, "child")
			return err
		}, func(err error) bool {
			return errors.Is(err, ErrSponsorNotEligible) || errors.Is(err, ErrPermissionDenied)
		}},
		{"the agent sponsors an agent", func(t *testing.T, f *ceilingFixture, a Principal) error {
			other := f.agentOf(t, "other", f.op.ID)
			_, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, other.ID, a.ID)
			return err
		}, func(err error) bool { return errors.Is(err, ErrSponsorNotEligible) }},
		{"being a sponsor gives no standing in the agent's channels", func(t *testing.T, f *ceilingFixture, a Principal) error {
			// The agent is in outside; its sponsor is not, and gains nothing.
			if _, err := f.s.AddChannelMember(ctx, "system", f.outside.ID, a.ID, 0); err != nil {
				t.Fatal(err)
			}
			if ok, err := f.s.CanDecideApprovals(ctx, f.outside.ID, f.op.ID); err != nil || ok {
				return errors.New("the sponsor may decide in the agent's channel")
			}
			if in, err := f.s.IsChannelMember(ctx, f.outside.ID, f.op.ID); err != nil || in {
				return errors.New("the sponsor is a member of the agent's channel")
			}
			return nil
		}, func(err error) bool { return err == nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCeilingFixture(t)
			agent := f.agentOf(t, "bot", f.op.ID)
			if err := tt.do(t, f, agent); !tt.want(err) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func isExceeds(err error) bool {
	var e *DelegationExceedsSponsorError
	return errors.As(err, &e)
}

// TestManifestWidens is the widening classifier: what a writer who is
// neither an owner, the sponsor nor the host may not do.
func TestManifestWidens(t *testing.T) {
	prev := &schema.AgentManifestV1{
		Tier:         schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead},
		Channels:     []schema.ChannelGrant{{ChannelID: 1, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}},
		RateLimits:   []schema.RateLimit{{Capability: schema.CapabilityMessagesRead, Max: 5, WindowSeconds: 60}},
	}
	base := func() schema.PutAgentManifestRequestV1 {
		return schema.PutAgentManifestRequestV1{DisplayName: "x", Tier: schema.AgentTierA,
			Capabilities: []schema.Capability{schema.CapabilityMessagesRead},
			Channels:     []schema.ChannelGrant{{ChannelID: 1, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}},
			RateLimits:   []schema.RateLimit{{Capability: schema.CapabilityMessagesRead, Max: 5, WindowSeconds: 60}}}
	}
	for _, tt := range []struct {
		name string
		prev *schema.AgentManifestV1
		edit func(r *schema.PutAgentManifestRequestV1)
		want bool
	}{
		{"the same", prev, func(*schema.PutAgentManifestRequestV1) {}, false},
		{"a new name", prev, func(r *schema.PutAgentManifestRequestV1) { r.DisplayName = "y" }, false},
		{"a capability dropped", prev, func(r *schema.PutAgentManifestRequestV1) { r.Capabilities = nil }, false},
		{"a channel dropped", prev, func(r *schema.PutAgentManifestRequestV1) { r.Channels = nil }, false},
		{"a limit tightened", prev, func(r *schema.PutAgentManifestRequestV1) { r.RateLimits[0].Max = 4 }, false},
		{"a capability added", prev, func(r *schema.PutAgentManifestRequestV1) {
			r.Capabilities = append(r.Capabilities, schema.CapabilityMessagesPost)
		}, true},
		{"a channel permission added", prev, func(r *schema.PutAgentManifestRequestV1) {
			r.Channels[0].Permissions = append(r.Channels[0].Permissions, schema.ChannelPermissionPost)
		}, true},
		{"a channel added", prev, func(r *schema.PutAgentManifestRequestV1) {
			r.Channels = append(r.Channels, schema.ChannelGrant{ChannelID: 2, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
		}, true},
		{"a limit removed", prev, func(r *schema.PutAgentManifestRequestV1) { r.RateLimits = nil }, true},
		{"a limit loosened", prev, func(r *schema.PutAgentManifestRequestV1) { r.RateLimits[0].WindowSeconds = 30 }, true},
		{"the tier changed", prev, func(r *schema.PutAgentManifestRequestV1) { r.Tier = schema.AgentTierH }, true},
		{"a first manifest", nil, func(*schema.PutAgentManifestRequestV1) {}, true},
		{"an empty first manifest", nil, func(r *schema.PutAgentManifestRequestV1) {
			r.Capabilities, r.Channels, r.RateLimits = nil, nil, nil
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := base()
			tt.edit(&r)
			if got := manifestWidens(tt.prev, r); got != tt.want {
				t.Errorf("manifestWidens = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCeilingOnChangeTriggers: each change to a sponsor that can move its
// ceiling writes the agent's suspended rows in the change's own
// transaction: a removal, a leave, a ban, a lost owner mark and a turned-off
// cell.
func TestCeilingOnChangeTriggers(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// sponsor is op unless owner is set: then owner2, who loses the mark.
		owner  bool
		change func(t *testing.T, f *ceilingFixture, sponsor Principal) error
		perm   bool
	}{
		{"removed", false, func(_ *testing.T, f *ceilingFixture, sp Principal) error {
			_, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, sp.ID, f.owner.ID)
			return err
		}, false},
		{"left", false, func(_ *testing.T, f *ceilingFixture, sp Principal) error {
			return f.s.LeaveChannel(ctx, f.c.ID, sp.ID, time.Now())
		}, false},
		{"banned", false, func(_ *testing.T, f *ceilingFixture, sp Principal) error {
			_, err := f.s.BanChannelMember(ctx, f.ownerA, f.c.ID, sp.ID, f.owner.ID)
			return err
		}, false},
		{"owner mark lost", true, func(_ *testing.T, f *ceilingFixture, sp Principal) error {
			no := false
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, sp.ID, RoleOperator, &no)
			return err
		}, false},
		{"cell turned off", false, func(_ *testing.T, f *ceilingFixture, _ Principal) error {
			doc, err := f.s.Permissions(ctx)
			if err != nil {
				return err
			}
			_, err = f.s.PutPermissions(ctx, f.ownerA, f.owner.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision,
				Changes: []schema.PermissionChangeV1{{Permission: schema.PermManageChannels, Role: schema.PermissionRoleOperator, Granted: false}}}, time.Now())
			return err
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCeilingFixture(t)
			sponsor := f.op
			if tt.owner {
				sponsor = f.owner2
			}
			agent := f.agentOf(t, "bot", sponsor.ID)
			req := grantReq(rw(f.c.ID), rw(f.d.ID))
			if tt.perm {
				req = grantReq(schema.ChannelGrant{ChannelID: f.c.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
				req.Capabilities = append(req.Capabilities, schema.CapabilityAdminAct)
				req.Permissions = []schema.Permission{schema.PermManageChannels}
				req.Admin = &schema.AgentAdminV1{ApprovalChannelID: f.c.ID}
			}
			if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, agent.ID, req); err != nil {
				t.Fatal(err)
			}
			if err := tt.change(t, f, sponsor); err != nil {
				t.Fatal(err)
			}
			rows := auditRowsOf(t, f.s, schema.AuditActionAgentGrantSuspended)
			if len(rows) == 0 {
				t.Fatal("no agent_grant_suspended row")
			}
			for _, r := range rows {
				want := "channel:"
				if !tt.owner {
					want += itoa(f.c.ID) + "/"
				}
				if tt.perm {
					want = "permission:manage_channels"
				}
				if !strings.Contains(r.Detail, want) {
					t.Errorf("row %+v does not name %s", r, want)
				}
			}
			var n int
			if err := f.s.db.QueryRow("SELECT COUNT(*) FROM agent_grant_suspensions WHERE agent_id = ?", agent.ID).Scan(&n); err != nil || n != len(rows) {
				t.Errorf("recorded suspensions = %d, %v; want %d", n, err, len(rows))
			}
		})
	}
}

// TestAgentGrantCeilingMigration is decision D-B5-2: on upgrade an agent
// already above its backfilled sponsor's ceiling is moved to the lowest-id
// owner, audited and noticed once per agent, and no permittedTx or
// agent-scope answer changes. An agent within the ceiling keeps its sponsor.
func TestAgentGrantCeilingMigration(t *testing.T) {
	ctx := context.Background()
	const v = agentGrantSuspensionsMigrationNumber
	s := storeAtVersion(t, filepath.Join(t.TempDir(), "conch.db"), v-1)
	for _, stmt := range []string{
		freezePeople,
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(20, 'agent', 'over-channel', 'over-channel', 'over-channel', 'member', 0, 1, 0, 20),
			(21, 'agent', 'within', 'within', 'within', 'member', 0, 1, 0, 21),
			(22, 'agent', 'over-permission', 'over-permission', 'over-permission', 'member', 0, 1, 0, 22)`,
		`INSERT INTO channels (id, name, name_key, name_skel, created_at) VALUES (1, 'ops', 'ops', 'ops', 1), (2, 'mine', 'mine', 'mine', 1)`,
		`INSERT INTO channel_members (channel_id, principal_id, created_at, via) VALUES (2, 2, 1, 'added'), (1, 2, 1, 'operator_standing')`,
		// operators do not hold manage_channels here.
		`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES ('operator', 'manage_channels', 0, 1)`,
		`INSERT INTO agent_manifests (principal_id, display_name, tier, capabilities, channels, rate_limits, permissions, admin, created_at, updated_at) VALUES
			(20, 'a', 'A', '["messages.read"]', '[{"channel_id":1,"permissions":["read"]}]', '[]', '[]', '', 20, 20),
			(21, 'b', 'A', '["messages.read"]', '[{"channel_id":2,"permissions":["read","post"]}]', '[]', '[]', '', 21, 21),
			(22, 'c', 'A', '["messages.read","admin.act"]', '[{"channel_id":2,"permissions":["read"]}]', '[]', '["manage_channels"]', '{"approval_channel_id":2}', 22, 22)`,
		`INSERT INTO agent_sponsors (agent_id, sponsor_id, set_by, set_at) VALUES (20, 2, 'migration', 1), (21, 2, 'migration', 1), (22, 2, 'migration', 1)`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	agents := []int64{20, 21, 22}
	// Before: the answers of the server before the ceiling, which held
	// every listed grant while the sponsor was eligible.
	type answers struct {
		manifests map[int64]schema.AgentManifestV1
		held      map[string]bool
	}
	read := func(ceiling bool) answers {
		out := answers{manifests: map[int64]schema.AgentManifestV1{}, held: map[string]bool{}}
		dctx := WithAdminDispatch(ctx)
		for _, id := range agents {
			var m schema.AgentManifestV1
			var err error
			if ceiling {
				var ok bool
				m, ok, err = s.AgentManifestForAct(ctx, id)
				if !ok {
					t.Fatalf("agent %d refused at use after the upgrade", id)
				}
			} else {
				m, err = s.AgentManifestByPrincipal(ctx, id)
			}
			if err != nil {
				t.Fatal(err)
			}
			out.manifests[id] = m
			for _, perm := range schema.Permissions {
				var ok bool
				if ceiling {
					ok, err = permittedTx(dctx, s.db, id, perm)
				} else {
					ok, err = heldBeforeSponsors(dctx, s, id, perm)
				}
				if err != nil {
					t.Fatal(err)
				}
				out.held[itoa(id)+"/"+string(perm)] = ok
			}
		}
		return out
	}
	before := read(false)
	advanceStore(t, s, v)
	after := read(true)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("the upgrade changed an answer:\nbefore %+v\n after %+v", before, after)
	}
	want := map[int64]int64{20: 1, 21: 2, 22: 1}
	for id, sp := range want {
		if got, _, err := s.AgentSponsor(ctx, id); err != nil || got != sp {
			t.Errorf("agent %d sponsor = %d, %v; want %d", id, got, err, sp)
		}
	}
	rows := auditRowsOf(t, s, schema.AuditActionAgentSponsorReassigned)
	if len(rows) != 2 || rows[0].Detail != "from=principal:2 to=principal:1 reason=upgrade_over_ceiling" || rows[0].Actor != migrationActor {
		t.Errorf("reassigned rows = %+v", rows)
	}
	var notices []string
	r, err := s.db.Query("SELECT principal_id, agent_name FROM account_notices WHERE kind = ? ORDER BY id", string(schema.AccountNoticeKindAgentSponsorReassigned))
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var who int64
		var name string
		if err := r.Scan(&who, &name); err != nil {
			t.Fatal(err)
		}
		notices = append(notices, itoa(who)+"="+name)
	}
	_ = r.Close()
	if !reflect.DeepEqual(notices, []string{"1=over-channel", "1=over-permission"}) {
		t.Errorf("notices = %v, want one per agent to the owner", notices)
	}
	if n := len(auditRowsOf(t, s, schema.AuditActionAgentGrantSuspended)); n != 0 {
		t.Errorf("the upgrade suspended %d grants", n)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// TestCeilingHeldAtTheLaterChecks: the checks made after the gate, inside a
// later transaction, read the agent's manifest with its sponsor's ceiling
// applied (issue #3150): a translation's delivery check, the admin door's
// message read for a removal, and an answer to an intervention. Each is
// allowed before the sponsor leaves c and refused after.
func TestCeilingHeldAtTheLaterChecks(t *testing.T) {
	ctx := context.Background()
	t.Run("translation reader", func(t *testing.T) {
		f := newCeilingFixture(t)
		agent := f.agentOf(t, "bot", f.op.ID)
		if _, _, err := f.s.PutAgentManifest(ctx, "system", agent.ID, grantReq(rw(f.c.ID), rw(f.d.ID))); err != nil {
			t.Fatal(err)
		}
		stands := func(ch Channel) bool {
			t.Helper()
			ok, err := translationReaderStandsTx(ctx, f.s.db, agent.ID, ch.ID)
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}
		if !stands(f.c) {
			t.Fatal("the agent does not stand in c before the removal")
		}
		if _, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID); err != nil {
			t.Fatal(err)
		}
		if stands(f.c) {
			t.Error("a translation is delivered on a suspended read grant")
		}
		if !stands(f.d) {
			t.Error("the grant in d was refused too")
		}
	})
	t.Run("admin door message read", func(t *testing.T) {
		f := newCeilingFixture(t)
		agent := f.agentOf(t, "bot", f.op.ID)
		if _, err := f.s.AddChannelMember(ctx, "system", f.c.ID, agent.ID, 0); err != nil {
			t.Fatal(err)
		}
		// The owner grants manage_channels (op holds it) with d as the
		// approval channel; the read grant is in c.
		req := grantReq(rw(f.c.ID), rw(f.d.ID))
		req.Capabilities = append(req.Capabilities, schema.CapabilityAdminAct)
		req.Permissions = []schema.Permission{schema.PermManageChannels}
		req.Admin = &schema.AgentAdminV1{ApprovalChannelID: f.d.ID}
		if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, agent.ID, req); err != nil {
			t.Fatal(err)
		}
		var ids [2]int64
		for i := range ids {
			msg, err := f.s.InsertMessageV1(ctx, f.c.ID, f.op.ID, "remove me", nil, PostingAuthenticated)
			if err != nil {
				t.Fatal(err)
			}
			ids[i] = msg.ID
		}
		dctx := WithAdminDispatch(ctx)
		reader := Reader{PrincipalID: agent.ID, Scoped: true}
		if _, err := f.s.RemoveMessage(dctx, f.c.ID, reader, ids[0], principalActor(agent.ID), 0, time.Now()); err != nil {
			t.Fatalf("removal before = %v", err)
		}
		if _, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.RemoveMessage(dctx, f.c.ID, reader, ids[1], principalActor(agent.ID), 0, time.Now()); !errors.Is(err, ErrMessageNotFound) {
			t.Errorf("removal after = %v, want ErrMessageNotFound", err)
		}
	})
	t.Run("intervention answer", func(t *testing.T) {
		w := newInterventionWorld(t)
		first := w.mustAsk(t, w.rWide, w.alice, schema.InterventionKindCancel)
		second := w.mustAsk(t, w.rWide, w.alice, schema.InterventionKindCancel)
		sponsor, err := w.s.CreatePrincipal(ctx, PrincipalHuman, "ceiling-sponsor")
		if err != nil {
			t.Fatal(err)
		}
		// An operator in none of the run's channels sponsors the agent.
		for _, stmt := range []struct {
			q    string
			args []any
		}{
			{"UPDATE principals SET role = 'operator' WHERE id = ?", []any{sponsor.ID}},
			{"DELETE FROM agent_sponsors WHERE agent_id = ?", []any{w.agt.ID}},
			{"INSERT INTO agent_sponsors (agent_id, sponsor_id, set_by, set_at) VALUES (?, ?, 'test', 1)", []any{w.agt.ID, sponsor.ID}},
		} {
			if _, err := w.s.db.Exec(stmt.q, stmt.args...); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := w.ack(first.ID, schema.InterventionStateAcknowledged, ""); !errors.Is(err, ErrAgentOverCeiling) {
			t.Fatalf("answer with the sponsor outside the run's channel = %v, want ErrAgentOverCeiling", err)
		}
		if _, err := w.s.AddChannelMember(ctx, "system", w.ch.ID, sponsor.ID, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := w.s.db.Exec("UPDATE channel_members SET via = 'added' WHERE channel_id = ? AND principal_id = ?", w.ch.ID, sponsor.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := w.ack(second.ID, schema.InterventionStateAcknowledged, ""); err != nil {
			t.Errorf("answer with the sponsor an ordinary member = %v", err)
		}
	})
}
