package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Membership provenance (issue #3147). viaFixture is a small community:
// root the owner; opal an operator holding manage_channels; carol, dave,
// erin plain members; helper an agent granted manage_channels (the AI-admin
// door). carol made cove (private) and dock (public) and manages both by
// creation; root made keep (private) and manages it by creation, so root is
// an ordinary manager there and nowhere else.
type viaFixture struct {
	t                      *testing.T
	s                      *Store
	ctx                    context.Context
	now                    time.Time
	owner, op, carol, dave Principal
	erin, agent            Principal
	cove, dock, keep       Channel
}

func newViaFixture(t *testing.T) *viaFixture {
	t.Helper()
	ctx := context.Background()
	f := &viaFixture{t: t, s: openTestStore(t), ctx: ctx, now: time.Now().Truncate(time.Millisecond)}
	f.s.OnAdminActionPermission(testAdminActionPermission)
	var err error
	if f.owner, _, _, err = f.s.BootstrapOperator(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	f.op = f.human("opal")
	if _, err := f.s.SetRole(ctx, principalActor(f.owner.ID), f.owner.ID, f.op.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	f.carol, f.dave, f.erin = f.human("carol"), f.human("dave"), f.human("erin")
	if f.agent, err = f.s.CreatePrincipal(ctx, PrincipalAgent, "helper"); err != nil {
		t.Fatal(err)
	}
	f.cove = f.create(f.carol, "cove", schema.ChannelPrivate)
	f.dock = f.create(f.carol, "dock", schema.ChannelPublic)
	f.keep = f.create(f.owner, "keep", schema.ChannelPrivate)
	admin, err := f.s.CreateChannel(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{f.owner.ID, f.agent.ID} {
		if _, err := f.s.AddChannelMember(ctx, "system", admin.ID, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.owner.ID), f.agent.ID, schema.PutAgentManifestRequestV1{
		DisplayName:  "helper",
		Tier:         schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead},
		Channels:     []schema.ChannelGrant{{ChannelID: admin.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}},
		Permissions:  []schema.Permission{schema.PermManageChannels},
		Admin:        &schema.AgentAdminV1{ApprovalChannelID: admin.ID},
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *viaFixture) human(name string) Principal {
	f.t.Helper()
	p, err := f.s.CreatePrincipal(f.ctx, PrincipalHuman, name)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *viaFixture) create(by Principal, name string, v schema.ChannelVisibility) Channel {
	f.t.Helper()
	ch, err := f.s.CreateChannelV1(f.ctx, ChannelCreate{CallerID: by.ID, Name: name, Visibility: v, Attempts: 30}, f.now)
	if err != nil {
		f.t.Fatalf("create %s: %v", name, err)
	}
	return ch
}

// put is PUT .../members/{id} by actor.
func (f *viaFixture) put(actor Principal, ch Channel, target Principal, manages *bool) error {
	_, err := f.s.PutChannelMember(f.ctx, principalActor(actor.ID), ch.ID, target.ID, actor.ID, nil, manages)
	return err
}

func (f *viaFixture) join(ctx context.Context, ch Channel, p Principal) error {
	_, err := f.s.JoinChannel(ctx, ch.ID, p.ID, f.now)
	return err
}

func (f *viaFixture) publicise(actor Principal, ch Channel) error {
	public := schema.ChannelPublic
	_, err := f.s.ChannelSettings(f.ctx, principalActor(actor.ID), actor.ID, ch.ID, ChannelSettingsChange{Visibility: &public}, f.now)
	return err
}

// credentialCtx is ctx authenticated with a new credential for holder that
// issuer made. A holder's own is made by the host (issued_by NULL), which is
// never foreign: only an act_as_members holder issues one by principal.
func (f *viaFixture) credentialCtx(issuer, holder Principal) context.Context {
	f.t.Helper()
	actor := principalActor(issuer.ID)
	if issuer.ID == holder.ID {
		actor = systemActor
	}
	cred, _, err := f.s.CreateCredential(f.ctx, actor, holder.ID, "cli", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return WithActingCredential(f.ctx, cred.ID)
}

// via reads the stored provenance of p in ch, and its manages_ordinary.
func (f *viaFixture) via(ch Channel, p Principal) (schema.ChannelMembershipVia, bool) {
	f.t.Helper()
	var via string
	var ordinary bool
	if err := f.s.db.QueryRow("SELECT via, manages_ordinary FROM channel_members WHERE channel_id = ? AND principal_id = ?",
		ch.ID, p.ID).Scan(&via, &ordinary); err != nil {
		f.t.Fatalf("read via of %s in %s: %v", p.Name, ch.Name, err)
	}
	return schema.ChannelMembershipVia(via), ordinary
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestMembershipViaByPath is every insert path by every kind of actor: the
// via each writes, and whether a manager grant it makes is ordinary.
func TestMembershipViaByPath(t *testing.T) {
	yes := boolPtr(true)
	tests := []struct {
		name string
		// do makes the membership under test and names it.
		do           func(t *testing.T, f *viaFixture) (Channel, Principal)
		want         schema.ChannelMembershipVia
		wantOrdinary bool // manages_ordinary
	}{
		{"creator of a private channel", func(_ *testing.T, f *viaFixture) (Channel, Principal) { return f.cove, f.carol },
			schema.ChannelMembershipViaAdded, true},
		{"creator of a public channel", func(_ *testing.T, f *viaFixture) (Channel, Principal) { return f.dock, f.carol },
			schema.ChannelMembershipViaAdded, true},
		{"owner creator", func(_ *testing.T, f *viaFixture) (Channel, Principal) { return f.keep, f.owner },
			schema.ChannelMembershipViaAdded, true},
		{"creator acting with someone else's credential", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			ch, err := f.s.CreateChannelV1(f.credentialCtx(f.op, f.dave), ChannelCreate{CallerID: f.dave.ID, Name: "den",
				Visibility: schema.ChannelPrivate, Attempts: 30}, f.now)
			mustDo(t, err)
			return ch, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"ordinary manager adds by id", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
			return f.cove, f.dave
		}, schema.ChannelMembershipViaAdded, false},
		{"ordinary manager adds by name", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			_, _, err := f.s.AddChannelMemberIfAbsent(f.ctx, principalActor(f.carol.ID), f.cove.ID, f.carol.ID, MemberTarget{Name: "dave"}, nil, false)
			mustDo(t, err)
			return f.cove, f.dave
		}, schema.ChannelMembershipViaAdded, false},
		{"operator adds themselves on standing", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.op, f.cove, f.op, nil))
			return f.cove, f.op
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"operator adds themselves to a public channel on standing", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.op, f.dock, f.op, nil))
			return f.dock, f.op
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"operator adds someone else on standing", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.op, f.cove, f.dave, nil))
			return f.cove, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"owner adds themselves by name on standing", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			_, _, err := f.s.AddChannelMemberIfAbsent(f.ctx, principalActor(f.owner.ID), f.cove.ID, f.owner.ID, MemberTarget{ID: f.owner.ID}, nil, false)
			mustDo(t, err)
			return f.cove, f.owner
		}, schema.ChannelMembershipViaOperatorStanding, false},
		// A member-manager may not add an operator (ADR-010 §3.2), so the
		// manager here is root, keep's creator.
		{"the same operator added by a manager", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			_, _, err := f.s.AddChannelMemberIfAbsent(f.ctx, principalActor(f.owner.ID), f.keep.ID, f.owner.ID, MemberTarget{ID: f.op.ID}, nil, false)
			mustDo(t, err)
			return f.keep, f.op
		}, schema.ChannelMembershipViaAdded, false},
		{"operator appoints a manager on standing in the add", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.op, f.cove, f.dave, yes))
			return f.cove, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"a manager appointed on standing adds on standing (manager hop)", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil)) // dave's own row is added
			_, err := f.s.SetChannelMemberManages(f.ctx, principalActor(f.op.ID), f.cove.ID, f.dave.ID, true, f.op.ID)
			mustDo(t, err)
			mustDo(t, f.put(f.dave, f.cove, f.erin, nil))
			return f.cove, f.erin
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"a manager appointed by an ordinary manager", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.owner, f.keep, f.dave, yes))
			return f.keep, f.dave
		}, schema.ChannelMembershipViaAdded, true},
		{"that manager's adds", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.owner, f.keep, f.dave, yes))
			mustDo(t, f.put(f.dave, f.keep, f.erin, nil))
			return f.keep, f.erin
		}, schema.ChannelMembershipViaAdded, false},
		{"a manager grant revoked and given again on standing", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			for _, on := range []bool{false, true} {
				_, err := f.s.SetChannelMemberManages(f.ctx, principalActor(f.op.ID), f.cove.ID, f.carol.ID, on, f.op.ID)
				mustDo(t, err)
			}
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
			return f.cove, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"AI-admin door", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			_, err := f.s.PutChannelMember(WithAdminDispatch(f.ctx), principalActor(f.agent.ID), f.cove.ID, f.dave.ID, f.agent.ID, nil, nil)
			mustDo(t, err)
			return f.cove, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"no principal", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			_, err := f.s.AddChannelMember(f.ctx, "system", f.cove.ID, f.dave.ID, 0)
			mustDo(t, err)
			return f.cove, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"guest added by an operator", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			g, err := f.s.CreateGuest(f.ctx, "system", NewGuest{Origin: schema.GuestOriginAddress, Idle: time.Hour, Absolute: 2 * time.Hour})
			mustDo(t, err)
			mustDo(t, f.put(f.op, f.cove, g.Principal, nil))
			return f.cove, g.Principal
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"self-join of a public channel", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.join(f.ctx, f.dock, f.dave))
			return f.dock, f.dave
		}, schema.ChannelMembershipViaSelfJoin, false},
		{"self-join after a flip on standing", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.publicise(f.op, f.cove))
			mustDo(t, f.join(f.ctx, f.cove, f.dave))
			return f.cove, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"the flipping operator's own self-join", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.publicise(f.op, f.cove))
			mustDo(t, f.join(f.ctx, f.cove, f.op))
			return f.cove, f.op
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"self-join after an ordinary manager's flip", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.publicise(f.owner, f.keep))
			mustDo(t, f.join(f.ctx, f.keep, f.dave))
			return f.keep, f.dave
		}, schema.ChannelMembershipViaSelfJoin, false},
		{"self-join with someone else's credential", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.join(f.credentialCtx(f.op, f.dave), f.dock, f.dave))
			return f.dock, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"self-join with the joiner's own credential", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.join(f.credentialCtx(f.dave, f.dave), f.dock, f.dave))
			return f.dock, f.dave
		}, schema.ChannelMembershipViaSelfJoin, false},
		{"ordinary manager acting with someone else's credential", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			_, err := f.s.PutChannelMember(f.credentialCtx(f.op, f.carol), principalActor(f.carol.ID), f.cove.ID, f.dave.ID, f.carol.ID, nil, nil)
			mustDo(t, err)
			return f.cove, f.dave
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"ordinary manager acting with their own credential", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			_, err := f.s.PutChannelMember(f.credentialCtx(f.carol, f.carol), principalActor(f.carol.ID), f.cove.ID, f.dave.ID, f.carol.ID, nil, nil)
			mustDo(t, err)
			return f.cove, f.dave
		}, schema.ChannelMembershipViaAdded, false},
		{"a re-add after removal records its own", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			mustDo(t, f.put(f.op, f.cove, f.dave, nil))
			_, err := f.s.RemoveChannelMember(f.ctx, principalActor(f.op.ID), f.cove.ID, f.dave.ID, f.op.ID)
			mustDo(t, err)
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
			return f.cove, f.dave
		}, schema.ChannelMembershipViaAdded, false},
		{"a member link's landing channel its maker manages", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			return f.keep, f.redeem(t, f.owner, "keep")
		}, schema.ChannelMembershipViaInvite, false},
		{"a member link's private landing channel its maker does not manage", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			return f.cove, f.redeem(t, f.owner, "cove")
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"a member link's landing channel that is public by its own rules", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			return f.dock, f.redeem(t, f.owner, "dock")
		}, schema.ChannelMembershipViaInvite, false},
		// opal makes bay, so she is its ordinary manager and holds
		// manage_channels, which a landing channel needs.
		{"a member link made with someone else's credential", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			bay := f.create(f.op, "bay", schema.ChannelPrivate)
			return bay, f.redeemWith(t, f.credentialCtx(f.owner, f.op), f.op, "bay")
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"the same link made with the maker's own credential", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			bay := f.create(f.op, "bay", schema.ChannelPrivate)
			return bay, f.redeemWith(t, f.credentialCtx(f.op, f.op), f.op, "bay")
		}, schema.ChannelMembershipViaInvite, false},
		{"a link whose credential is unrecorded (made before migration 80)", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			link := f.link(t, f.owner, "keep")
			if _, err := f.s.db.Exec("UPDATE invites SET credential_issuer = NULL WHERE id = ?", link.Invite.ID); err != nil {
				t.Fatal(err)
			}
			r, err := f.s.RedeemInvite(f.ctx, HashInviteCode(link.Code), "newbie", f.now)
			mustDo(t, err)
			return f.keep, r.Principal
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"guest admission by an invite whose maker manages the channel", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			link := f.link(t, f.owner, "keep")
			g, err := f.s.CreateGuest(f.ctx, "system", NewGuest{Origin: schema.GuestOriginInvite, InviteID: link.Invite.ID, InvitedBy: f.owner.ID,
				Channels: []int64{f.keep.ID}, Idle: time.Hour, Absolute: 2 * time.Hour})
			mustDo(t, err)
			return f.keep, g.Principal
		}, schema.ChannelMembershipViaInvite, false},
		{"guest admission by the open address", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			g, err := f.s.CreateGuest(f.ctx, "system", NewGuest{Origin: schema.GuestOriginAddress, Channels: []int64{f.dock.ID}, Idle: time.Hour, Absolute: 2 * time.Hour})
			mustDo(t, err)
			return f.dock, g.Principal
		}, schema.ChannelMembershipViaOperatorStanding, false},
		{"open sign-up's default channel", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			legacyJoinSettings(t, f.s, schema.PutJoinSettingsRequestV1{OpenJoining: ptrMode(schema.OpenJoiningAccount), OpenChannels: &[]string{"dock"}})
			a, err := f.s.JoinAsAccount(f.ctx, "newcomer", testRecord("n"), f.now)
			mustDo(t, err)
			return f.dock, a.Principal
		}, schema.ChannelMembershipViaOperatorStanding, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			ch, p := tt.do(t, f)
			via, ordinary := f.via(ch, p)
			if via != tt.want || ordinary != tt.wantOrdinary {
				t.Errorf("via of %s in %s = %s, manages_ordinary %t; want %s, %t", p.Name, ch.Name, via, ordinary, tt.want, tt.wantOrdinary)
			}
			// The store reads what it wrote.
			m, err := f.s.ListChannelMembers(f.ctx, ch.ID)
			mustDo(t, err)
			for _, row := range m {
				if row.PrincipalID == p.ID && row.Via != tt.want {
					t.Errorf("ListChannelMembers via = %s, want %s", row.Via, tt.want)
				}
			}
			var breakGlass int
			mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM channel_members WHERE via = 'break_glass'").Scan(&breakGlass))
			if breakGlass != 0 {
				t.Errorf("%d memberships are break_glass on a single-community server", breakGlass)
			}
		})
	}
}

// link is a member link by maker landing in the named channels.
func (f *viaFixture) link(t *testing.T, maker Principal, landing ...string) schema.CreateInviteResponseV2 {
	t.Helper()
	return f.linkWith(t, f.ctx, maker, landing...)
}

// linkWith is link made with ctx's credential.
func (f *viaFixture) linkWith(t *testing.T, ctx context.Context, maker Principal, landing ...string) schema.CreateInviteResponseV2 {
	t.Helper()
	req := schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, LandingChannels: landing}
	resp, err := f.s.CreateMemberLink(ctx, principalActor(maker.ID), maker.ID, req, InviteOptions{}, f.now)
	mustDo(t, err)
	return resp
}

// redeemWith makes a member link with ctx's credential and redeems it,
// returning the joiner.
func (f *viaFixture) redeemWith(t *testing.T, ctx context.Context, maker Principal, landing ...string) Principal {
	t.Helper()
	link := f.linkWith(t, ctx, maker, landing...)
	r, err := f.s.RedeemInvite(f.ctx, HashInviteCode(link.Code), "newbie", f.now)
	mustDo(t, err)
	return r.Principal
}

// redeem makes a member link by maker landing in the named channels and
// redeems it, returning the joiner.
func (f *viaFixture) redeem(t *testing.T, maker Principal, landing ...string) Principal {
	t.Helper()
	link := f.link(t, maker, landing...)
	r, err := f.s.RedeemInvite(f.ctx, HashInviteCode(link.Code), "newbie", f.now)
	mustDo(t, err)
	return r.Principal
}

// TestMembershipViaEveryInsert is the source check of the acceptance
// criteria: every INSERT INTO channel_members in the store names via, but
// the two written before migration 80 adds the column (migration 8's
// backfill and migration 40's default-channel step), and no store file
// writes break_glass: the value appears only in the column's CHECK.
func TestMembershipViaEveryInsert(t *testing.T) {
	files, err := filepath.Glob("*.go")
	mustDo(t, err)
	insert := regexp.MustCompile(`(?is)INSERT\s+(?:OR\s+\w+\s+)?INTO\s+channel_members\s*\(([^)]*)\)`)
	premigration := map[string]int{"store.go": 1, "community.go": 1}
	seen := map[string]int{}
	breakGlass := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file) // #nosec G304 -- a source file of this package, from the glob above
		mustDo(t, err)
		for _, m := range insert.FindAllStringSubmatch(string(src), -1) {
			cols := strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
			hasVia := false
			for _, c := range cols {
				hasVia = hasVia || c == "via"
			}
			if hasVia {
				continue
			}
			seen[file]++
			if seen[file] > premigration[file] {
				t.Errorf("%s: INSERT INTO channel_members (%s) does not set via", file, strings.Join(cols, ", "))
			}
		}
		if file != "membership_via.go" {
			breakGlass += strings.Count(string(src), "break_glass") + strings.Count(string(src), "ChannelMembershipViaBreakGlass")
		}
	}
	for file, n := range premigration {
		if seen[file] != n {
			t.Errorf("%s: %d inserts without via before migration %d, want %d; update this test's list", file, seen[file], membershipViaMigration, n)
		}
	}
	if breakGlass != 0 {
		t.Errorf("break_glass is named %d times outside membership_via.go: no single-community path may write it", breakGlass)
	}
	if got := namedMigrations[membershipViaMigration-1].name; got != "membership_via" {
		t.Errorf("migration %d is %q, want membership_via; renumber membershipViaMigration", membershipViaMigration, got)
	}
}

// TestMembershipViaColumnRefusesUnknown: the column takes only the five
// values.
func TestMembershipViaColumnRefusesUnknown(t *testing.T) {
	f := newViaFixture(t)
	for _, v := range []string{"", "ordinary", "ADDED"} {
		if _, err := f.s.db.Exec("UPDATE channel_members SET via = ? WHERE channel_id = ?", v, f.cove.ID); err == nil {
			t.Errorf("via %q was stored", v)
		}
	}
	if _, err := f.s.db.Exec("UPDATE channel_members SET via = NULL WHERE channel_id = ?", f.cove.ID); err == nil {
		t.Error("a NULL via was stored")
	}
}

// TestMembershipViaBackfill runs migration 80 over a database holding each
// case the backfill tells apart, the columns rewound away, and checks what
// every row reads, the one audit row and that nothing else changed.
func TestMembershipViaBackfill(t *testing.T) {
	path := t.TempDir() + "/conch.db"
	s := openTestStoreAt(t, path)
	f := &viaFixture{t: t, s: s, ctx: context.Background(), now: time.Now().Truncate(time.Millisecond)}
	var err error
	if f.owner, _, _, err = s.BootstrapOperator(f.ctx, "root"); err != nil {
		t.Fatal(err)
	}
	f.op = f.human("opal")
	if _, err := s.SetRole(f.ctx, principalActor(f.owner.ID), f.owner.ID, f.op.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	f.carol, f.dave, f.erin = f.human("carol"), f.human("dave"), f.human("erin")
	frank, gina, heidi, ivan := f.human("frank"), f.human("gina"), f.human("heidi"), f.human("ivan")
	f.cove = f.create(f.carol, "cove", schema.ChannelPrivate)
	f.dock = f.create(f.carol, "dock", schema.ChannelPublic)
	f.keep = f.create(f.owner, "keep", schema.ChannelPrivate)
	flip := f.create(f.carol, "flip", schema.ChannelPrivate)
	bay := f.create(f.carol, "bay", schema.ChannelPrivate)
	// kim has held a credential root issued, so none of her acts can be
	// shown to be her own: her creator row, her self-join and her add stay
	// standing.
	kim, lou := f.human("kim"), f.human("lou")
	f.credentialCtx(f.owner, kim)
	glen := f.create(kim, "glen", schema.ChannelPrivate)
	later := func() { f.now = f.now.Add(time.Second) }

	later()
	mustDo(t, f.put(f.carol, f.cove, f.dave, nil)) // rule 6: added
	mustDo(t, f.join(f.ctx, f.dock, f.erin))       // rule 4: self_join
	mustDo(t, f.put(f.op, f.cove, f.op, nil))      // rule 4, private: operator_standing
	_, err = s.AddChannelMember(f.ctx, "system", f.keep.ID, frank.ID, 0)
	mustDo(t, err)                                 // rule 3: operator_standing
	mustDo(t, f.put(f.op, f.cove, frank, nil))     // rule 7: operator_standing
	mustDo(t, f.publicise(f.op, flip))             // rule 1: flip is not public by its own rules
	mustDo(t, f.join(f.ctx, flip, gina))           // rule 4: operator_standing
	newbie := f.redeem(t, f.owner, "keep", "cove") // rule 5: invite in keep, operator_standing in cove
	for _, on := range []bool{false, true} {       // rule 2: carol's grant in bay is not ordinary
		_, err := s.SetChannelMemberManages(f.ctx, principalActor(f.op.ID), bay.ID, f.carol.ID, on, f.op.ID)
		mustDo(t, err)
	}
	mustDo(t, f.put(f.carol, bay, ivan, nil)) // rule 6 refused: operator_standing
	mustDo(t, f.put(kim, glen, lou, nil))     // rule 6, kim unprovable: operator_standing
	mustDo(t, f.join(f.ctx, f.dock, kim))     // rule 4, kim unprovable: operator_standing
	// An ambiguous row: added by heidi, who never managed cove.
	if _, err := s.db.Exec("INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, via) VALUES (?, ?, ?, ?, 0, 'added')",
		f.cove.ID, gina.ID, heidi.ID, f.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	settingsBefore := tableDump(t, s, "SELECT key, value FROM server_settings ORDER BY key")
	auditBefore := countRows(t, s, "audit_events")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	rewind, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	mustDo(t, err)
	for _, stmt := range []string{
		"DROP TRIGGER dm_conversations_no_update",              // migration 98 (issue #3951); it comes back without the column
		"ALTER TABLE dm_conversations DROP COLUMN newest_file", // migration 98
		"CREATE TRIGGER dm_conversations_no_update BEFORE UPDATE ON dm_conversations BEGIN SELECT RAISE(ABORT, 'a conversation never changes'); END",
		"DROP TABLE invite_credentials",                          // migration 97 (issue #3556)
		"DROP TABLE channel_voice_mutes",                         // migration 96 (issue #3607)
		"DROP TRIGGER channels_room_stays_closed",                // migration 95 (issue #3236)
		"DROP TRIGGER channels_room_starts_empty",                // migration 95 (issue #3236)
		"DROP TRIGGER messages_only_body_changes",                // migration 95; it and the three below come back with it
		"DROP TRIGGER message_removals_no_delete",                // migration 95
		"DROP TRIGGER message_revisions_no_delete",               // migration 95
		"DROP TRIGGER message_guest_attribution_no_delete",       // migration 95
		"DROP INDEX messages_by_bot_trigger",                     // migration 95
		"DROP INDEX runs_by_message",                             // migration 95
		"DROP INDEX runs_by_bot_trigger",                         // migration 95
		"DROP TABLE temporary_room_creations",                    // migration 94 (issue #3233), after this one
		"DROP TABLE temporary_room_settings",                     // migration 94
		"ALTER TABLE channels DROP COLUMN temporary",             // migration 94
		"ALTER TABLE channels DROP COLUMN lobby_id",              // migration 94
		"ALTER TABLE channels DROP COLUMN room_owner_id",         // migration 94
		"ALTER TABLE channels DROP COLUMN capacity",              // migration 94
		"ALTER TABLE channels DROP COLUMN temporary_room_lobby",  // migration 94
		"ALTER TABLE channels DROP COLUMN room_name_pattern",     // migration 94
		"ALTER TABLE channels DROP COLUMN room_default_capacity", // migration 94
		"ALTER TABLE channels DROP COLUMN room_default_access",   // migration 94
		"ALTER TABLE credentials DROP COLUMN made_with",          // migration 93 (issue #3415), after this one
		"ALTER TABLE hooks DROP COLUMN made_with",                // migration 93
		"ALTER TABLE sign_in_links DROP COLUMN made_with",        // migration 93
		// migration 91 (issue #3084), after this one; the table's indexes go with it
		"DROP INDEX credentials_recent_auth_passkey",
		"DROP INDEX credentials_minted_by_passkey",
		"ALTER TABLE credentials DROP COLUMN recent_auth_passkey_id",
		"ALTER TABLE credentials DROP COLUMN minted_by_passkey_id",
		"ALTER TABLE principals DROP COLUMN passkey_enrolled_at",
		"DROP INDEX principals_webauthn_user_handle",
		"ALTER TABLE principals DROP COLUMN webauthn_user_handle",
		"DROP TABLE passkeys",
		"DROP TRIGGER channel_members_bot_joined",              // migration 90 (issue #3189), after this one
		"DROP TABLE channel_notices",                           // migration 90, its triggers and index go with it
		"DROP TABLE agent_owned_channels",                      // migration 89 (issue #3152), after this one
		"DROP TABLE agent_scope_requests",                      // migration 88 (issue #3151), after this one
		"DROP TABLE agent_grant_suspensions",                   // migration 87 (issue #3150), after this one
		"DROP TABLE member_profile",                            // migration 86 (issue #3159), after this one
		"ALTER TABLE account_notices DROP COLUMN issuer_name",  // migration 85 (issue #3158), after this one
		"ALTER TABLE account_notices DROP COLUMN member_name",  // migration 85
		"ALTER TABLE account_notices DROP COLUMN channel_name", // migration 85
		"DROP TABLE permission_limit_no_cap",                   // migration 84 (issue #3157), after this one
		"ALTER TABLE audit_events DROP COLUMN sponsor",         // migration 83 (issue #3149), after this one
		"DROP TABLE agent_sponsors",                            // migration 82 (issue #3148), after this one
		"ALTER TABLE account_notices DROP COLUMN agent_name",   // migration 82
		"DROP TABLE permission_limits",                         // migration 81 (issue #3156), after this one
		"ALTER TABLE invites DROP COLUMN credential_issuer",
		"ALTER TABLE channels DROP COLUMN visibility_ordinary",
		"ALTER TABLE channel_members DROP COLUMN manages_ordinary",
		"ALTER TABLE channel_members DROP COLUMN via",
		fmt.Sprintf("PRAGMA user_version = %d", membershipViaMigration-1),
	} {
		if _, err := rewind.Exec(stmt); err != nil {
			t.Fatalf("rewind %q: %v", stmt, err)
		}
	}
	mustDo(t, rewind.Close())
	s = openTestStoreAt(t, path)
	f.s = s

	type row struct {
		ch           Channel
		p            Principal
		want         schema.ChannelMembershipVia
		wantOrdinary bool
	}
	for _, r := range []row{
		{f.cove, f.carol, schema.ChannelMembershipViaAdded, true},
		{f.dock, f.carol, schema.ChannelMembershipViaAdded, true},
		{f.keep, f.owner, schema.ChannelMembershipViaAdded, true},
		{bay, f.carol, schema.ChannelMembershipViaAdded, false},
		{f.cove, f.dave, schema.ChannelMembershipViaAdded, false},
		{f.dock, f.erin, schema.ChannelMembershipViaSelfJoin, false},
		{f.cove, f.op, schema.ChannelMembershipViaOperatorStanding, false},
		{f.keep, frank, schema.ChannelMembershipViaOperatorStanding, false},
		{f.cove, frank, schema.ChannelMembershipViaOperatorStanding, false},
		{flip, gina, schema.ChannelMembershipViaOperatorStanding, false},
		{f.keep, newbie, schema.ChannelMembershipViaInvite, false},
		{f.cove, newbie, schema.ChannelMembershipViaOperatorStanding, false},
		{bay, ivan, schema.ChannelMembershipViaOperatorStanding, false},
		{f.cove, gina, schema.ChannelMembershipViaOperatorStanding, false},
		{glen, kim, schema.ChannelMembershipViaOperatorStanding, false},
		{glen, lou, schema.ChannelMembershipViaOperatorStanding, false},
		{f.dock, kim, schema.ChannelMembershipViaOperatorStanding, false},
	} {
		if via, ordinary := f.via(r.ch, r.p); via != r.want || ordinary != r.wantOrdinary {
			t.Errorf("%s in %s: via %s, manages_ordinary %t; want %s, %t", r.p.Name, r.ch.Name, via, ordinary, r.want, r.wantOrdinary)
		}
	}
	for _, c := range []struct {
		ch   Channel
		want bool
	}{{f.dock, true}, {flip, false}, {f.cove, false}} {
		var got bool
		mustDo(t, s.db.QueryRow("SELECT visibility_ordinary FROM channels WHERE id = ?", c.ch.ID).Scan(&got))
		if got != c.want {
			t.Errorf("%s visibility_ordinary = %t, want %t", c.ch.Name, got, c.want)
		}
	}
	// One audit row, the counts of every row (the agent-free fixture's
	// eighteen), and nothing else written.
	if n := countRows(t, s, "audit_events"); n != auditBefore+1 {
		t.Errorf("the migration wrote %d audit rows, want 1", n-auditBefore)
	}
	var detail, actor string
	mustDo(t, s.db.QueryRow("SELECT actor, detail FROM audit_events WHERE action = ?", auditMembershipViaBackfilled).Scan(&actor, &detail))
	if want := "added=6 invite=1 self_join=1 operator_standing=10"; actor != systemActor || detail != want {
		t.Errorf("backfill audit = %s %q, want system %q", actor, detail, want)
	}
	if got := tableDump(t, s, "SELECT key, value FROM server_settings ORDER BY key"); got != settingsBefore {
		t.Errorf("server settings changed:\n%s\nwant\n%s", got, settingsBefore)
	}
}

// TestMembershipViaBackfillEmpty: a database with no membership gets no
// audit row.
func TestMembershipViaBackfillEmpty(t *testing.T) {
	s := openTestStore(t)
	var n int
	mustDo(t, s.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE action = ?", auditMembershipViaBackfilled).Scan(&n))
	if n != 0 {
		t.Errorf("a new database has %d backfill audit rows", n)
	}
}

// tableDump is query's rows, one per line.
func tableDump(t *testing.T, s *Store, query string) string {
	t.Helper()
	rows, err := s.db.Query(query)
	mustDo(t, err)
	defer func() { _ = rows.Close() }()
	var b strings.Builder
	for rows.Next() {
		var k, v string
		mustDo(t, rows.Scan(&k, &v))
		fmt.Fprintf(&b, "%s=%s\n", k, v)
	}
	mustDo(t, rows.Err())
	return b.String()
}
