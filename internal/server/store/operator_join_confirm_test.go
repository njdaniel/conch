package store

import (
	"context"
	"errors"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// The operator-join confirmation of a Private-profile server (Permissions V2
// B6e, issue #3160; D-B6-5). The fixture is viaFixture's: root the owner,
// opal an operator with manage_channels, carol the ordinary manager of cove
// (private) and dock (public), dave a member, helper the granted agent.

// setStoredProfile stores p as the member profile label alone, as the
// confirmation reads it; "" leaves no row, as on a server that has made no
// setup choice.
func (f *viaFixture) setStoredProfile(t *testing.T, p schema.MemberProfile) {
	t.Helper()
	if p == "" {
		return
	}
	mustDo(t, writeMemberProfileTx(f.ctx, f.s.db, p, f.owner.ID, f.now))
}

// auditCount is the number of audit rows with action.
func (f *viaFixture) auditCount(t *testing.T, action string) int {
	t.Helper()
	var n int
	mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE action = ?", action).Scan(&n))
	return n
}

// isMember reports whether p has a row in ch.
func (f *viaFixture) isMember(t *testing.T, ch Channel, p Principal) bool {
	t.Helper()
	var ok bool
	mustDo(t, f.s.db.QueryRow("SELECT EXISTS (SELECT 1 FROM channel_members WHERE channel_id = ? AND principal_id = ?)", ch.ID, p.ID).Scan(&ok))
	return ok
}

// TestOperatorJoinConfirmation is the table of profile × actor × channel
// visibility × confirmation, over both add routes (PUT by id and POST by id
// or name). Only an own join on standing of a private channel on a Private
// server without the confirmation is refused, and it writes nothing.
func TestOperatorJoinConfirmation(t *testing.T) {
	profiles := []schema.MemberProfile{"", schema.ProfilePrivate, schema.ProfileCommunity, schema.ProfileWorkplace, schema.ProfileCustom}
	type actorCase struct {
		name string
		// actor and target pick the principals; self says whether the add
		// is the actor's own, standing whether it is made on standing.
		actor, target  func(*viaFixture) Principal
		self, standing bool
		// put only: the target is not a person the POST route adds.
		putOnly bool
		// ctx, when set, is the request's context (an act-as credential).
		ctx func(*viaFixture) context.Context
	}
	actors := []actorCase{
		{name: "operator adds themselves", actor: func(f *viaFixture) Principal { return f.op }, target: func(f *viaFixture) Principal { return f.op }, self: true, standing: true},
		{name: "owner adds themselves", actor: func(f *viaFixture) Principal { return f.owner }, target: func(f *viaFixture) Principal { return f.owner }, self: true, standing: true},
		{name: "granted agent adds itself", actor: func(f *viaFixture) Principal { return f.agent }, target: func(f *viaFixture) Principal { return f.agent }, self: true, standing: true, putOnly: true},
		// Act-as: opal acts with a credential root issued, and adds root.
		// root's join through opal's hands is root's own, so it is
		// confirmed like one.
		{name: "operator adds the issuer of her credential", actor: func(f *viaFixture) Principal { return f.op }, target: func(f *viaFixture) Principal { return f.owner }, self: true, standing: true,
			ctx: func(f *viaFixture) context.Context { return f.credentialCtx(f.owner, f.op) }},
		{name: "operator adds someone else", actor: func(f *viaFixture) Principal { return f.op }, target: func(f *viaFixture) Principal { return f.dave }, standing: true},
		{name: "ordinary manager adds someone", actor: func(f *viaFixture) Principal { return f.carol }, target: func(f *viaFixture) Principal { return f.dave }},
		{name: "no principal (authentication off)", actor: func(*viaFixture) Principal { return Principal{} }, target: func(f *viaFixture) Principal { return f.op }},
	}
	type route struct {
		name string
		do   func(ctx context.Context, f *viaFixture, actor, target Principal, ch Channel, confirm bool) error
	}
	routes := []route{
		{"put", func(ctx context.Context, f *viaFixture, actor, target Principal, ch Channel, confirm bool) error {
			// A granted agent acts only through the AI-admin door.
			if actor.Kind == PrincipalAgent {
				ctx = WithAdminDispatch(ctx)
			}
			_, err := f.s.PutChannelMemberConfirmed(ctx, principalActor(actor.ID), ch.ID, target.ID, actor.ID, nil, nil, confirm)
			return err
		}},
		{"add by id", func(ctx context.Context, f *viaFixture, actor, target Principal, ch Channel, confirm bool) error {
			_, _, err := f.s.AddChannelMemberIfAbsent(ctx, principalActor(actor.ID), ch.ID, actor.ID, MemberTarget{ID: target.ID}, nil, confirm)
			return err
		}},
		{"add by name", func(ctx context.Context, f *viaFixture, actor, target Principal, ch Channel, confirm bool) error {
			_, _, err := f.s.AddChannelMemberIfAbsent(ctx, principalActor(actor.ID), ch.ID, actor.ID, MemberTarget{Name: target.Name}, nil, confirm)
			return err
		}},
	}
	for _, profile := range profiles {
		for _, a := range actors {
			for _, private := range []bool{true, false} {
				for _, confirm := range []bool{false, true} {
					for _, r := range routes {
						if a.putOnly && r.name != "put" {
							continue
						}
						label := string(profile)
						if label == "" {
							label = "none"
						}
						vis := "public"
						if private {
							vis = "private"
						}
						name := label + "/" + a.name + "/" + vis + "/" + r.name
						if confirm {
							name += "/confirmed"
						}
						t.Run(name, func(t *testing.T) {
							f := newViaFixture(t)
							f.setStoredProfile(t, profile)
							ch := f.dock
							if private {
								ch = f.cove
							}
							actor, target := a.actor(f), a.target(f)
							addedBefore := f.auditCount(t, AuditMemberAdded)
							standingBefore := len(f.standingAudit(t))
							ctx := f.ctx
							if a.ctx != nil {
								ctx = a.ctx(f)
							}
							err := r.do(ctx, f, actor, target, ch, confirm)
							wantRefused := profile == schema.ProfilePrivate && a.self && a.standing && private && !confirm
							if wantRefused {
								if !errors.Is(err, ErrOperatorJoinNeedsConfirmation) {
									t.Fatalf("err = %v, want ErrOperatorJoinNeedsConfirmation", err)
								}
								if f.isMember(t, ch, target) {
									t.Error("the refused join wrote a membership")
								}
								if got := f.auditCount(t, AuditMemberAdded); got != addedBefore {
									t.Errorf("member_added rows %d -> %d, want none written", addedBefore, got)
								}
								if got := len(f.standingAudit(t)); got != standingBefore {
									t.Errorf("standing audit rows %d -> %d, want none written", standingBefore, got)
								}
								if got := f.standingNotices(t); len(got) != 0 {
									t.Errorf("notices = %v, want none", got)
								}
								return
							}
							mustDo(t, err)
							if !f.isMember(t, ch, target) {
								t.Fatal("the add wrote no membership")
							}
							// A join on standing of a private channel, the
							// confirmed one included, is announced and
							// audited as #3158 has it; nothing else is.
							announced := a.standing && actor.ID != 0 && private
							if got := len(f.standingAudit(t)) - standingBefore; (got == 1) != announced {
								t.Errorf("standing audit rows written = %d, want announced %v", got, announced)
							}
							if got := f.standingNotices(t); (len(got["carol"]) == 1) != announced {
								t.Errorf("notices = %v, want carol told: %v", got, announced)
							}
						})
					}
				}
			}
		}
	}
}

// TestOperatorJoinConfirmationExistingMember: a write on an operator who is
// already in the channel joins no one, so it needs no confirmation on a
// Private server: the rights change goes through.
func TestOperatorJoinConfirmationExistingMember(t *testing.T) {
	f := newViaFixture(t)
	mustDo(t, f.put(f.op, f.cove, f.op, nil))
	f.setStoredProfile(t, schema.ProfilePrivate)
	no := false
	changed, err := f.s.PutChannelMember(f.ctx, principalActor(f.op.ID), f.cove.ID, f.op.ID, f.op.ID, &no)
	mustDo(t, err)
	if changed {
		t.Error("added = true for a member already in the channel")
	}
	if _, added, err := f.s.AddChannelMemberIfAbsent(f.ctx, principalActor(f.op.ID), f.cove.ID, f.op.ID, MemberTarget{ID: f.op.ID}, nil, false); err != nil || added {
		t.Errorf("add of a member already in = %v, %v; want unchanged, no error", added, err)
	}
}

// TestOperatorJoinConfirmationUnconfirmedDefault: PutChannelMember, the call
// with no confirmation, is refused like an unconfirmed request, so a caller
// that never heard of the confirmation fails closed.
func TestOperatorJoinConfirmationUnconfirmedDefault(t *testing.T) {
	f := newViaFixture(t)
	f.setStoredProfile(t, schema.ProfilePrivate)
	if err := f.put(f.op, f.cove, f.op, nil); !errors.Is(err, ErrOperatorJoinNeedsConfirmation) {
		t.Fatalf("err = %v, want ErrOperatorJoinNeedsConfirmation", err)
	}
	if _, _, err := f.s.AddChannelMemberByName(f.ctx, principalActor(f.op.ID), f.cove.ID, f.op.ID, "opal"); !errors.Is(err, ErrOperatorJoinNeedsConfirmation) {
		t.Fatalf("by name: err = %v, want ErrOperatorJoinNeedsConfirmation", err)
	}
}
