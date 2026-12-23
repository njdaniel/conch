package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The member-like agent grants in the store (Permissions V2 B5h, issue
// #3152): channels.create_owned, channels.join_public and directory.read,
// each held to its sponsor's ceiling at write, at use and on change, and none
// giving moderation or reach beyond a member.

// memberGrantReq is a manifest granting messages.read, messages.post and
// caps, with the channel grants given.
func memberGrantReq(caps []schema.Capability, channels ...schema.ChannelGrant) schema.PutAgentManifestRequestV1 {
	req := grantReq(channels...)
	req.Capabilities = append(req.Capabilities, caps...)
	return req
}

// setCells is the owner's PUT /v1/permissions of the given cells.
func (f *ceilingFixture) setCells(t *testing.T, changes ...schema.PermissionChangeV1) {
	t.Helper()
	ctx := context.Background()
	doc, err := f.s.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PutPermissions(ctx, f.ownerA, f.owner.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: changes}, time.Now()); err != nil {
		t.Fatalf("put permissions %+v: %v", changes, err)
	}
}

// createCells turns channel creation off (or on) for both roles, operators
// included: the cell a sponsor's create_owned ceiling reads.
func createCells(on bool) []schema.PermissionChangeV1 {
	var out []schema.PermissionChangeV1
	for _, r := range []schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator} {
		for _, p := range []schema.Permission{schema.PermCreatePublicChannels, schema.PermCreatePrivateChannels} {
			out = append(out, schema.PermissionChangeV1{Permission: p, Role: r, Granted: on})
		}
	}
	return out
}

func memberCell(p schema.Permission, on bool) schema.PermissionChangeV1 {
	return schema.PermissionChangeV1{Permission: p, Role: schema.PermissionRoleMember, Granted: on}
}

// TestMemberLikeCeilingRows is each member-like capability's ceiling row for
// each sponsor, at write (a sponsor's own write adds it or is refused
// delegation_exceeds_sponsor), at use (the suspended list) and on change
// (agent_grant_suspended when the cells move under it, then restored).
func TestMemberLikeCeilingRows(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		cap  schema.Capability
		// owner: the sponsor is an owner (no ceiling).
		owner bool
		// cellsOff: what turns the sponsor's row off, nil if nothing can
		// (an operator always holds see_member_directory, and an eligible
		// sponsor could always self-join).
		cellsOff []schema.PermissionChangeV1
	}{
		{"create_owned, operator", schema.CapabilityChannelsCreateOwned, false, createCells(false)},
		{"create_owned, owner", schema.CapabilityChannelsCreateOwned, true, nil},
		{"join_public, operator", schema.CapabilityChannelsJoinPublic, false, nil},
		{"join_public, owner", schema.CapabilityChannelsJoinPublic, true, nil},
		{"directory.read, operator", schema.CapabilityDirectoryRead, false, nil},
		{"directory.read, owner", schema.CapabilityDirectoryRead, true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newCeilingFixture(t)
			sponsor := f.op
			if tt.owner {
				sponsor = f.owner2
			}
			key := suspensionKey(schema.SuspendedGrantV1{Capability: tt.cap})

			// A widening: only an owner, the sponsor or the host may add it.
			agent := f.agentOf(t, "bot", sponsor.ID)
			if !manifestWidens(&schema.AgentManifestV1{}, memberGrantReq([]schema.Capability{tt.cap})) {
				t.Fatalf("adding %s is not a widening", tt.cap)
			}
			if !tt.owner {
				if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op2.ID), agent.ID, memberGrantReq([]schema.Capability{tt.cap})); !errors.Is(err, ErrManifestWidenNotPermitted) {
					t.Fatalf("another operator adds %s: %v, want ErrManifestWidenNotPermitted", tt.cap, err)
				}
			}

			// At write, over the ceiling: refused, naming the capability.
			if tt.cellsOff != nil {
				f.setCells(t, tt.cellsOff...)
				_, _, err := f.s.PutAgentManifest(ctx, principalActor(sponsor.ID), agent.ID, memberGrantReq([]schema.Capability{tt.cap}))
				var over *DelegationExceedsSponsorError
				if !errors.As(err, &over) || over.Grant.Capability != tt.cap || over.Grant.Reason != "" {
					t.Fatalf("write above the ceiling: %v, want DelegationExceedsSponsorError for %s", err, tt.cap)
				}
				// The owner is refused too: the ceiling binds whoever writes.
				if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, agent.ID, memberGrantReq([]schema.Capability{tt.cap})); !errors.As(err, &over) {
					t.Fatalf("owner's write above the sponsor's ceiling: %v, want DelegationExceedsSponsorError", err)
				}
				f.setCells(t, createCells(true)...)
			}

			// Within it: stored, nothing suspended.
			if _, _, err := f.s.PutAgentManifest(ctx, principalActor(sponsor.ID), agent.ID, memberGrantReq([]schema.Capability{tt.cap})); err != nil {
				t.Fatalf("the sponsor's write: %v", err)
			}
			if list, err := f.s.AgentSuspendedGrants(ctx, agent.ID); err != nil || len(list) != 0 {
				t.Fatalf("suspended after the write = %+v, %v", list, err)
			}
			if tt.cellsOff == nil {
				return
			}

			// On change: the cells move, the capability is suspended on its
			// own, audited and gone from what the agent may use.
			f.setCells(t, tt.cellsOff...)
			list, err := f.s.AgentSuspendedGrants(ctx, agent.ID)
			if err != nil || len(list) != 1 || list[0].Capability != tt.cap || list[0].Reason != schema.SuspendedGrantSponsorLacksPermission {
				t.Fatalf("suspended after the change = %+v, %v; want %s", list, err, tt.cap)
			}
			if err := list[0].Validate(); err != nil {
				t.Errorf("the entry is not one a server may send: %v", err)
			}
			rows := auditRowsOf(t, f.s, schema.AuditActionAgentGrantSuspended)
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "grant="+key) {
				t.Fatalf("agent_grant_suspended rows = %+v, want one for %s", rows, key)
			}
			m, _, ok, err := f.s.AgentManifestForActCeiling(ctx, agent.ID)
			if err != nil || !ok || m.Allows(tt.cap) {
				t.Fatalf("at use: allows %s = %v (%v, %v), want false", tt.cap, m.Allows(tt.cap), ok, err)
			}
			f.setCells(t, createCells(true)...)
			if rows := auditRowsOf(t, f.s, schema.AuditActionAgentGrantRestored); len(rows) != 1 || !strings.Contains(rows[0].Detail, "grant="+key) {
				t.Fatalf("agent_grant_restored rows = %+v, want one for %s", rows, key)
			}
		})
	}
}

// ownedFixture is a ceilingFixture with an agent op sponsors holding
// channels.create_owned, and one owner2 sponsors holding it too.
type ownedFixture struct {
	*ceilingFixture
	bot, ownerBot Principal
}

func newOwnedFixture(t *testing.T) *ownedFixture {
	t.Helper()
	ctx := context.Background()
	f := &ownedFixture{ceilingFixture: newCeilingFixture(t)}
	caps := []schema.Capability{schema.CapabilityChannelsCreateOwned}
	f.bot = f.agentOf(t, "bot", f.op.ID)
	f.ownerBot = f.agentOf(t, "owner-bot", f.owner2.ID)
	for _, a := range []struct {
		id      int64
		sponsor int64
	}{{f.bot.ID, f.op.ID}, {f.ownerBot.ID, f.owner2.ID}} {
		if _, _, err := f.s.PutAgentManifest(ctx, principalActor(a.sponsor), a.id, memberGrantReq(caps)); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *ownedFixture) create(t *testing.T, agentID int64, name string, v schema.ChannelVisibility) (Channel, error) {
	t.Helper()
	return f.s.CreateChannelV1(context.Background(), ChannelCreate{CallerID: agentID, Name: name, Visibility: v, Attempts: 30}, time.Now())
}

// TestAgentCreatesOwnedChannel is channels.create_owned at use: allowed
// where the member cell and the sponsor allow it, public or private; refused
// without the capability, above the ceiling and against the member cell; and
// the channel it makes is owned, audited with the agent and its sponsor, and
// gives it no manager standing.
func TestAgentCreatesOwnedChannel(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		setup   func(t *testing.T, f *ownedFixture)
		agent   func(f *ownedFixture) Principal
		vis     schema.ChannelVisibility
		wantErr error
		// wantPerm: a ChannelCreatePermissionError for this permission.
		wantPerm schema.Permission
	}{
		{name: "operator-sponsored, public", vis: schema.ChannelPublic},
		{name: "operator-sponsored, private", vis: schema.ChannelPrivate},
		{name: "owner-sponsored, private", agent: func(f *ownedFixture) Principal { return f.ownerBot }, vis: schema.ChannelPrivate},
		{name: "without the capability", vis: schema.ChannelPublic, wantErr: ErrAgentGrantMissing,
			setup: func(t *testing.T, f *ownedFixture) {
				if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), f.bot.ID, memberGrantReq(nil)); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "sponsor lost the permission", vis: schema.ChannelPublic, wantErr: ErrAgentOverCeiling,
			setup: func(t *testing.T, f *ownedFixture) { f.setCells(t, createCells(false)...) }},
		{name: "member cell off, owner-sponsored", agent: func(f *ownedFixture) Principal { return f.ownerBot }, vis: schema.ChannelPublic,
			wantPerm: schema.PermCreatePublicChannels,
			setup: func(t *testing.T, f *ownedFixture) {
				f.setCells(t, memberCell(schema.PermCreatePublicChannels, false))
			}},
		{name: "member cell off for private only, public still allowed", vis: schema.ChannelPublic,
			setup: func(t *testing.T, f *ownedFixture) {
				f.setCells(t, memberCell(schema.PermCreatePrivateChannels, false))
			}},
		{name: "sponsor demoted", vis: schema.ChannelPublic, wantErr: ErrAgentMayNotAct,
			setup: func(t *testing.T, f *ownedFixture) {
				if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op.ID, RoleMember, nil); err != nil {
					t.Fatal(err)
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newOwnedFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			agent := f.bot
			if tt.agent != nil {
				agent = tt.agent(f)
			}
			before := countRows(t, f.s, "channels")
			ch, err := f.create(t, agent.ID, "made-by-agent", tt.vis)
			if tt.wantPerm != "" {
				var denied *ChannelCreatePermissionError
				if !errors.As(err, &denied) || denied.Perm != tt.wantPerm {
					t.Fatalf("err = %v, want ChannelCreatePermissionError for %s", err, tt.wantPerm)
				}
			} else if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				if after := countRows(t, f.s, "channels"); after != before {
					t.Errorf("a refused creation made %d channels", after-before)
				}
				return
			}
			if ch.Manages || ch.Visibility != tt.vis {
				t.Errorf("channel = %+v, want visibility %s and manages false", ch, tt.vis)
			}
			m, err := f.s.channelMember(ctx, ch.ID, agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			if m.CanDecide || m.Manages {
				t.Errorf("the agent's row = %+v, want can_decide and manages off", m)
			}
			if owned, err := f.s.AgentOwnsChannel(ctx, ch.ID, agent.ID); err != nil || !owned {
				t.Errorf("owned = %v, %v", owned, err)
			}
			if manages, err := f.s.ManagesChannel(ctx, ch.ID, agent.ID); err != nil || manages {
				t.Errorf("ManagesChannel = %v, %v; want false", manages, err)
			}
			if decides, err := f.s.CanDecideApprovals(ctx, ch.ID, agent.ID); err != nil || decides {
				t.Errorf("CanDecideApprovals = %v, %v; want false", decides, err)
			}
			var actor, detail, sponsor string
			if err := f.s.db.QueryRow(`SELECT actor, detail, COALESCE(sponsor, '') FROM audit_events WHERE action = ? AND subject = ?`,
				AuditChannelCreated, channelSubject(ch.ID)).Scan(&actor, &detail, &sponsor); err != nil {
				t.Fatal(err)
			}
			wantSponsor := principalActor(f.sponsorOf(t, agent.ID))
			if actor != principalActor(agent.ID) || sponsor != wantSponsor || !strings.Contains(detail, "agent_owned=1") || !strings.Contains(detail, "limited=1") {
				t.Errorf("channel_created = actor %q sponsor %q detail %q; want the agent, %s, agent_owned=1 and limited=1", actor, sponsor, detail, wantSponsor)
			}
			var n int
			if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = ? AND subject = ?`,
				AuditMemberManageGranted, channelSubject(ch.ID)).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Errorf("%d member_manage_granted rows; the agent is never its channel's manager", n)
			}
			// The stored manifest is unchanged: the owned channel's access
			// is implicit, written nowhere.
			stored, err := f.s.AgentManifestByPrincipal(ctx, agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(stored.Channels) != 0 {
				t.Errorf("the stored manifest gained channel grants: %+v", stored.Channels)
			}
		})
	}
}

// channelMember is channelMemberTx for a test.
func (s *Store) channelMember(ctx context.Context, channelID, principalID int64) (ChannelMember, error) {
	return channelMemberTx(ctx, s.db, channelID, principalID)
}

// TestAgentCreationsCountAgainstLimits: an agent is always capped. Its
// creations count against channels_per_member (and its refused tries
// against the daily bound) as a member's do.
func TestAgentCreationsCountAgainstLimits(t *testing.T) {
	f := newOwnedFixture(t)
	f.s.SetLimitCeilings(LimitCeilings{schema.LimitChannelsPerMember: BoundOf(1)})
	if _, err := f.s.db.Exec(`DELETE FROM permission_limit_no_cap`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.create(t, f.bot.ID, "first", schema.ChannelPublic); err != nil {
		t.Fatalf("first creation: %v", err)
	}
	_, err := f.create(t, f.bot.ID, "second", schema.ChannelPublic)
	var capped *ChannelCapError
	if !errors.As(err, &capped) || capped.Count != 1 {
		t.Fatalf("second creation: %v, want ChannelCapError at count 1", err)
	}
	// The owner-sponsored agent is capped as well: its sponsor's
	// manage_channels is not its own.
	if _, err := f.create(t, f.ownerBot.ID, "owner-first", schema.ChannelPublic); err != nil {
		t.Fatal(err)
	}
	if _, err := f.create(t, f.ownerBot.ID, "owner-second", schema.ChannelPublic); !errors.As(err, &capped) {
		t.Fatalf("owner-sponsored second creation: %v, want ChannelCapError", err)
	}
}

// TestSponsorAndAgentsShareTheChannelCap: a capped sponsor and its agents
// share one lifetime budget (issue #3152): with the sponsor one short of the
// cap, its agent's creation spends the last one and then both are refused.
// A sponsor holding manage_channels is uncapped, and its agent keeps only
// its own cap.
func TestSponsorAndAgentsShareTheChannelCap(t *testing.T) {
	const limit = 5
	tests := []struct {
		name string
		// sponsorCapped withholds manage_channels from operators, so op
		// creates as a capped creator.
		sponsorCapped bool
		// wantShared is whether both are refused after the agent's one.
		wantShared bool
	}{
		{"capped sponsor shares its budget", true, true},
		{"uncapped sponsor leaves the agent its own cap", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newOwnedFixture(t)
			f.s.SetLimitCeilings(LimitCeilings{schema.LimitChannelsPerMember: BoundOf(limit)})
			if _, err := f.s.db.Exec(`DELETE FROM permission_limit_no_cap`); err != nil {
				t.Fatal(err)
			}
			if tt.sponsorCapped {
				f.setCells(t, schema.PermissionChangeV1{Permission: schema.PermManageChannels, Role: schema.PermissionRoleOperator, Granted: false})
			}
			// The fixture's own channels count: the sponsor makes the rest
			// up to one short of the cap.
			made, err := channelsCreatedTx(context.Background(), f.s.db, principalActor(f.op.ID))
			if err != nil {
				t.Fatal(err)
			}
			for i := made; i < limit-1; i++ {
				if _, err := f.create(t, f.op.ID, fmt.Sprintf("sponsor-%d", i), schema.ChannelPublic); err != nil {
					t.Fatalf("the sponsor's creation %d: %v", i, err)
				}
			}
			if _, err := f.create(t, f.bot.ID, "agent-1", schema.ChannelPublic); err != nil {
				t.Fatalf("the agent's creation: %v", err)
			}
			var capped *ChannelCapError
			_, sponsorErr := f.create(t, f.op.ID, "sponsor-last", schema.ChannelPublic)
			_, agentErr := f.create(t, f.bot.ID, "agent-2", schema.ChannelPublic)
			if got := errors.As(sponsorErr, &capped); got != tt.wantShared {
				t.Errorf("the sponsor's next creation: %v, want refused %v", sponsorErr, tt.wantShared)
			}
			if got := errors.As(agentErr, &capped); got != tt.wantShared {
				t.Errorf("the agent's next creation: %v, want refused %v", agentErr, tt.wantShared)
			}
			if tt.wantShared && capped.Count != limit {
				t.Errorf("the refusal counts %d, want the shared %d", capped.Count, limit)
			}
		})
	}
}

// TestOwnedChannelWritesAreReadAndPostOnly: in the write's own transaction
// the implicit grant of a channel the agent created passes a write that
// needs post, and no other (issue #3152): a net post, a whisper and an
// upload need an explicit grant within the ceiling.
func TestOwnedChannelWritesAreReadAndPostOnly(t *testing.T) {
	f := newOwnedFixture(t)
	ch, err := f.create(t, f.bot.ID, "workroom", schema.ChannelPublic)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		perm schema.ChannelPermission
		want error
	}{
		{schema.ChannelPermissionPost, nil},
		{schema.ChannelPermissionPostNet, ErrAgentOverCeiling},
		{schema.ChannelPermissionWhisper, ErrAgentOverCeiling},
		{schema.ChannelPermissionWhisperAgent, ErrAgentOverCeiling},
		{schema.ChannelPermissionAttach, ErrAgentOverCeiling},
	} {
		t.Run(string(tt.perm), func(t *testing.T) {
			err := f.s.withReadTx(context.Background(), func(tx execer) error {
				return agentMayWriteInChannelTx(context.Background(), tx, f.bot.ID, ch.ID, tt.perm)
			})
			if !errors.Is(err, tt.want) {
				t.Errorf("a write needing %s = %v, want %v", tt.perm, err, tt.want)
			}
		})
	}
}

// TestOwnedChannelAccessFollowsTheCeiling: the creator reads and posts in its
// channel while it holds create_owned within the ceiling, and not otherwise,
// at the gate and in the write's own transaction; nothing else is implied.
func TestOwnedChannelAccessFollowsTheCeiling(t *testing.T) {
	ctx := context.Background()
	f := newOwnedFixture(t)
	ch, err := f.create(t, f.bot.ID, "workroom", schema.ChannelPublic)
	if err != nil {
		t.Fatal(err)
	}
	allows := func(perm schema.ChannelPermission) bool {
		t.Helper()
		m, _, ok, err := f.s.AgentManifestForActCeiling(ctx, f.bot.ID)
		if err != nil || !ok {
			t.Fatalf("manifest for act: %v, %v", ok, err)
		}
		return m.AllowsChannel(ch.ID, perm)
	}
	post := func() error {
		_, err := f.s.InsertMessageV1(ctx, ch.ID, f.bot.ID, "hello", nil, PostingAuthenticated)
		return err
	}
	if !allows(schema.ChannelPermissionRead) || !allows(schema.ChannelPermissionPost) {
		t.Fatal("the creator cannot read and post in its channel")
	}
	for _, p := range []schema.ChannelPermission{schema.ChannelPermissionPostNet, schema.ChannelPermissionWhisper, schema.ChannelPermissionWhisperAgent, schema.ChannelPermissionAttach} {
		if allows(p) {
			t.Errorf("the creator holds %s in its channel", p)
		}
	}
	if err := post(); err != nil {
		t.Fatalf("the creator's post: %v", err)
	}

	// The sponsor loses the permission: the implicit grant goes, at the
	// gate and in the write's transaction.
	f.setCells(t, createCells(false)...)
	if allows(schema.ChannelPermissionRead) || allows(schema.ChannelPermissionPost) {
		t.Error("the creator keeps its channel's access above the ceiling")
	}
	if err := post(); !errors.Is(err, ErrAgentOverCeiling) {
		t.Errorf("post above the ceiling: %v, want ErrAgentOverCeiling", err)
	}
	f.setCells(t, createCells(true)...)
	if err := post(); err != nil {
		t.Errorf("post once restored: %v", err)
	}

	// A narrowing write that drops the capability ends it too.
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), f.bot.ID, memberGrantReq(nil)); err != nil {
		t.Fatal(err)
	}
	if allows(schema.ChannelPermissionPost) {
		t.Error("the creator keeps its channel's access without the capability")
	}
	if err := post(); !errors.Is(err, ErrAgentOverCeiling) {
		t.Errorf("post without the capability: %v, want ErrAgentOverCeiling", err)
	}

	// The access never raises a ceiling: the sponsor is not in the channel,
	// so an explicit grant there is still above it.
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), f.bot.ID, memberGrantReq(nil, rw(ch.ID))); err == nil {
		t.Error("the sponsor delegated a grant in a channel it is not in")
	}
}

// TestAgentAddsOnlySameSponsorAgents: in a channel it created, an agent adds
// only an agent with the same sponsor; never a person, another sponsor's
// agent, itself or a disabled agent, and never in a channel it did not make.
func TestAgentAddsOnlySameSponsorAgents(t *testing.T) {
	ctx := context.Background()
	f := newOwnedFixture(t)
	ch, err := f.create(t, f.bot.ID, "workroom", schema.ChannelPrivate)
	if err != nil {
		t.Fatal(err)
	}
	sibling := f.agentOf(t, "sibling", f.op.ID)
	disabledSibling := f.agentOf(t, "sleepy", f.op.ID)
	if _, err := f.s.db.Exec("UPDATE principals SET disabled_at = 1 WHERE id = ?", disabledSibling.ID); err != nil {
		t.Fatal(err)
	}
	// d is op's channel, which the agent is in but did not make.
	if _, err := f.s.AddChannelMember(ctx, "system", f.d.ID, f.bot.ID, 0); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		channel int64
		target  int64
		wantErr error
	}{
		{"same sponsor", ch.ID, sibling.ID, nil},
		{"same sponsor again (idempotent)", ch.ID, sibling.ID, nil},
		{"a person", ch.ID, f.alice.ID, ErrNotAddable},
		{"its sponsor", ch.ID, f.op.ID, ErrNotAddable},
		{"another sponsor's agent", ch.ID, f.ownerBot.ID, ErrNotAddable},
		{"itself", ch.ID, f.bot.ID, ErrNotAddable},
		{"a disabled sibling", ch.ID, disabledSibling.ID, ErrNotAddable},
		{"no such principal", ch.ID, 9999, ErrNotAddable},
		{"a channel it did not make", f.d.ID, sibling.ID, ErrManagerRefused},
		{"a channel it is not in", f.outside.ID, sibling.ID, ErrNotFound},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			added, err := f.s.AddAgentToOwnedChannel(ctx, tt.channel, f.bot.ID, tt.target, time.Now())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				if tt.target != f.bot.ID {
					if in, _ := f.s.IsChannelMember(ctx, tt.channel, tt.target); in && tt.channel == ch.ID {
						t.Errorf("a refused target is a member")
					}
				}
				return
			}
			if want := i == 0; added != want {
				t.Errorf("added = %v, want %v", added, want)
			}
			m, err := f.s.channelMember(ctx, tt.channel, tt.target)
			if err != nil || m.CanDecide || m.Manages || m.AddedBy != f.bot.ID {
				t.Errorf("the added row = %+v, %v; want can_decide and manages off, added by the agent", m, err)
			}
		})
	}
	// The added agent has no implicit access: that is the creator's alone.
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), sibling.ID, memberGrantReq([]schema.Capability{schema.CapabilityChannelsCreateOwned})); err != nil {
		t.Fatal(err)
	}
	m, _, _, err := f.s.AgentManifestForActCeiling(ctx, sibling.ID)
	if err != nil || m.AllowsChannel(ch.ID, schema.ChannelPermissionRead) {
		t.Errorf("the added agent reads the creator's channel: %v", err)
	}
	// Without the capability the creator adds nobody.
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), f.bot.ID, memberGrantReq(nil)); err != nil {
		t.Fatal(err)
	}
	other := f.agentOf(t, "late", f.op.ID)
	if _, err := f.s.AddAgentToOwnedChannel(ctx, ch.ID, f.bot.ID, other.ID, time.Now()); !errors.Is(err, ErrAgentGrantMissing) {
		t.Errorf("add without the capability: %v, want ErrAgentGrantMissing", err)
	}
}

// TestAgentCreatorHasNoModeration: the creator is never a manager, so every
// manager write by it is refused, and no person is added through it.
func TestAgentCreatorHasNoModeration(t *testing.T) {
	ctx := context.Background()
	f := newOwnedFixture(t)
	ch, err := f.create(t, f.bot.ID, "workroom", schema.ChannelPublic)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.JoinChannel(ctx, ch.ID, f.alice.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		do   func() error
	}{
		{"remove a person", func() error {
			_, err := f.s.RemoveChannelMember(ctx, principalActor(f.bot.ID), ch.ID, f.alice.ID, f.bot.ID)
			return err
		}},
		{"add a person", func() error {
			_, err := f.s.PutChannelMember(ctx, principalActor(f.bot.ID), ch.ID, f.op2.ID, f.bot.ID, nil)
			return err
		}},
		{"set can_decide", func() error {
			_, err := f.s.SetChannelMemberCanDecide(ctx, principalActor(f.bot.ID), ch.ID, f.alice.ID, true, f.bot.ID)
			return err
		}},
		{"ban a person", func() error {
			_, err := f.s.BanChannelMember(ctx, principalActor(f.bot.ID), ch.ID, f.alice.ID, f.bot.ID)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.do(); !errors.Is(err, ErrManagerRefused) {
				t.Errorf("err = %v, want ErrManagerRefused", err)
			}
		})
	}
}

// TestAgentJoinsPublicChannels is channels.join_public at use: held or not,
// a public or private channel, the sponsor's ceiling met or not; joining
// gives no read or post; leaving is only of what the agent joined or made.
func TestAgentJoinsPublicChannels(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		// held: the manifest holds join_public.
		held    bool
		channel func(f *ceilingFixture) Channel
		setup   func(t *testing.T, f *ceilingFixture, agent Principal, ch Channel)
		wantErr error
	}{
		{name: "held, public", held: true, channel: func(f *ceilingFixture) Channel { return f.c }},
		{name: "not held, public", channel: func(f *ceilingFixture) Channel { return f.c }, wantErr: ErrAgentGrantMissing},
		{name: "held, private", held: true, channel: func(f *ceilingFixture) Channel { return f.d }, wantErr: ErrNotFound},
		{name: "held, sponsor banned there", held: true, channel: func(f *ceilingFixture) Channel { return f.c }, wantErr: ErrChannelNotJoinable,
			setup: func(t *testing.T, f *ceilingFixture, _ Principal, ch Channel) {
				// A public channel owner2 makes, where op is banned.
				if _, err := f.s.JoinChannel(ctx, ch.ID, f.op.ID, time.Now()); err != nil && !errors.Is(err, ErrNotFound) {
					t.Fatal(err)
				}
				if _, err := f.s.BanChannelMember(ctx, f.ownerA, ch.ID, f.op.ID, f.owner.ID); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "held, agent banned there", held: true, channel: func(f *ceilingFixture) Channel { return f.c }, wantErr: ErrChannelNotJoinable,
			setup: func(t *testing.T, f *ceilingFixture, agent Principal, ch Channel) {
				if _, err := f.s.BanChannelMember(ctx, f.ownerA, ch.ID, agent.ID, f.owner.ID); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "held, sponsor demoted", held: true, channel: func(f *ceilingFixture) Channel { return f.c }, wantErr: ErrAgentMayNotAct,
			setup: func(t *testing.T, f *ceilingFixture, _ Principal, _ Channel) {
				if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op.ID, RoleMember, nil); err != nil {
					t.Fatal(err)
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newCeilingFixture(t)
			agent := f.agentOf(t, "bot", f.op.ID)
			var caps []schema.Capability
			if tt.held {
				caps = []schema.Capability{schema.CapabilityChannelsJoinPublic}
			}
			if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), agent.ID, memberGrantReq(caps)); err != nil {
				t.Fatal(err)
			}
			ch := tt.channel(f)
			if tt.setup != nil {
				tt.setup(t, f, agent, ch)
			}
			res, err := f.s.JoinChannel(ctx, ch.ID, agent.ID, time.Now())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("join: %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				if in, _ := f.s.IsChannelMember(ctx, ch.ID, agent.ID); in {
					t.Error("a refused agent is a member")
				}
				return
			}
			if !res.Added || res.Member.CanDecide || res.Member.Manages || res.Member.AddedBy != agent.ID {
				t.Errorf("join = %+v, want a new row with can_decide and manages off, made by the agent", res)
			}
			// Joining alone gives nothing.
			m, _, _, err := f.s.AgentManifestForActCeiling(ctx, agent.ID)
			if err != nil || m.AllowsChannel(ch.ID, schema.ChannelPermissionRead) || m.AllowsChannel(ch.ID, schema.ChannelPermissionPost) {
				t.Errorf("joining gave read or post: %v", err)
			}
			// Leaving a membership it made.
			if err := f.s.LeaveChannel(ctx, ch.ID, agent.ID, time.Now()); err != nil {
				t.Errorf("leave its own join: %v", err)
			}
		})
	}
}

// TestAgentLeavesOnlyItsOwnMemberships: a membership a person gave an agent
// is that person's to end.
func TestAgentLeavesOnlyItsOwnMemberships(t *testing.T) {
	ctx := context.Background()
	f := newCeilingFixture(t)
	agent := f.agentOf(t, "bot", f.op.ID)
	if _, err := f.s.AddChannelMember(ctx, f.ownerA, f.c.ID, agent.ID, f.owner.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.LeaveChannel(ctx, f.c.ID, agent.ID, time.Now()); !errors.Is(err, ErrAgentGrantMissing) {
		t.Fatalf("leave without the capability: %v, want ErrAgentGrantMissing", err)
	}
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), agent.ID, memberGrantReq([]schema.Capability{schema.CapabilityChannelsJoinPublic})); err != nil {
		t.Fatal(err)
	}
	if err := f.s.LeaveChannel(ctx, f.c.ID, agent.ID, time.Now()); !errors.Is(err, ErrAgentNotOwnMembership) {
		t.Fatalf("leave a person's add: %v, want ErrAgentNotOwnMembership", err)
	}
	if err := f.s.LeaveChannel(ctx, f.d.ID, agent.ID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("leave a channel it is not in: %v, want ErrNotFound", err)
	}
	if in, _ := f.s.IsChannelMember(ctx, f.c.ID, agent.ID); !in {
		t.Error("the refused leave removed the agent")
	}
}

// TestManagerRemovesSelfJoinedAgent: a channel's manager may remove an agent
// that joined the channel itself, and still not one a person added.
func TestManagerRemovesSelfJoinedAgent(t *testing.T) {
	ctx := context.Background()
	f := newCeilingFixture(t)
	// alice makes a public channel, so she is its (ordinary) manager.
	room, err := f.s.CreateChannelV1(ctx, ChannelCreate{CallerID: f.alice.ID, Name: "alices", Visibility: schema.ChannelPublic, Attempts: 30}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	joiner := f.agentOf(t, "joiner", f.op.ID)
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), joiner.ID, memberGrantReq([]schema.Capability{schema.CapabilityChannelsJoinPublic})); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.JoinChannel(ctx, room.ID, joiner.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	placed := f.agentOf(t, "placed", f.op.ID)
	if _, err := f.s.AddChannelMember(ctx, f.ownerA, room.ID, placed.ID, f.owner.ID); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		target  int64
		wantErr error
	}{
		{"a self-joined agent", joiner.ID, nil},
		{"an agent a person added", placed.ID, ErrManagerRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			removed, err := f.s.RemoveChannelMember(ctx, principalActor(f.alice.ID), room.ID, tt.target, f.alice.ID)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			in, _ := f.s.IsChannelMember(ctx, room.ID, tt.target)
			if (err == nil) != removed || in == removed {
				t.Errorf("removed = %v, still in = %v", removed, in)
			}
		})
	}
}

// TestAgentDirectoryIsItsSponsorsView: the agent's directory equals its
// sponsor's may-know view, with see_member_directory's member cell on and
// off, never lists anyone the sponsor may not know, and never carries the
// operator fields.
func TestAgentDirectoryIsItsSponsorsView(t *testing.T) {
	ctx := context.Background()
	for _, cellOn := range []bool{true, false} {
		name := "member cell off"
		if cellOn {
			name = "member cell on"
		}
		t.Run(name, func(t *testing.T) {
			f := newCeilingFixture(t)
			stranger, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "stranger")
			if err != nil {
				t.Fatal(err)
			}
			// alice shares c with op; stranger shares nothing with op.
			if _, err := f.s.JoinChannel(ctx, f.c.ID, f.alice.ID, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.AddChannelMember(ctx, "system", f.outside.ID, stranger.ID, 0); err != nil {
				t.Fatal(err)
			}
			if !cellOn {
				f.setCells(t, memberCell(schema.PermSeeMemberDirectory, false))
			}
			agent := f.agentOf(t, "bot", f.op.ID)
			if _, err := f.s.ListDirectoryForAgent(ctx, agent.ID, 0, 100); !errors.Is(err, ErrAgentGrantMissing) {
				t.Fatalf("without the capability: %v, want ErrAgentGrantMissing", err)
			}
			if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), agent.ID, memberGrantReq([]schema.Capability{schema.CapabilityDirectoryRead})); err != nil {
				t.Fatal(err)
			}
			got, err := f.s.ListDirectoryForAgent(ctx, agent.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			want, err := f.s.ListDirectory(ctx, DirectoryViewer{ID: f.op.ID, SeeAll: cellOn}, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			ids := func(r schema.ServerMembersResponseV1) []int64 {
				var out []int64
				for _, m := range r.Members {
					out = append(out, m.ID)
				}
				return out
			}
			if !slices.Equal(ids(got), ids(want)) || got.Scope != want.Scope {
				t.Fatalf("agent's directory = %v (%s), want the sponsor's view %v (%s)", ids(got), got.Scope, ids(want), want.Scope)
			}
			if !cellOn && slices.Contains(ids(got), stranger.ID) {
				t.Error("the agent sees someone its sponsor may not know")
			}
			for _, m := range got.Members {
				if m.Owner || m.VoiceAllowed != nil || m.MayInvite != nil || m.InvitedBy != nil {
					t.Errorf("operator fields for %d: %+v", m.ID, m)
				}
			}
			// The sponsor's own directory as an operator lists the stranger
			// either way: the agent's is bounded by the member cell.
			sponsorOwn, err := f.s.ListDirectory(ctx, DirectoryViewer{ID: f.op.ID, SeeAll: true, Operator: true}, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(ids(sponsorOwn), stranger.ID) {
				t.Error("the fixture's stranger is not in the operator's directory")
			}
		})
	}
}

// TestMemberLikeGrantRace: a sponsor's cells turned off while the agent
// creates channels never leaves a creation that the transaction's own
// ceiling read refused (run with -race).
func TestMemberLikeGrantRace(t *testing.T) {
	ctx := context.Background()
	f := newOwnedFixture(t)
	done := make(chan error, 1)
	go func() {
		doc, err := f.s.Permissions(ctx)
		if err == nil {
			_, err = f.s.PutPermissions(ctx, f.ownerA, f.owner.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: createCells(false)}, time.Now())
		}
		done <- err
	}()
	for i := range 5 {
		_, err := f.create(t, f.bot.ID, "race-"+string(rune('a'+i)), schema.ChannelPublic)
		if err != nil && !errors.Is(err, ErrAgentOverCeiling) {
			t.Fatalf("creation %d: %v", i, err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := f.create(t, f.bot.ID, "after", schema.ChannelPublic); !errors.Is(err, ErrAgentOverCeiling) {
		t.Fatalf("creation after the change: %v, want ErrAgentOverCeiling", err)
	}
}
