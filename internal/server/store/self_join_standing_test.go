package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// A self-join on standing (issue #3220): an operator who makes a private
// channel public on standing and joins it is announced to the channel's
// managers, audited, and on a Private-profile server confirmed, as an add of
// themselves would be. The fixture is viaFixture's: root the owner (the
// ordinary manager of keep), opal an operator with manage_channels, carol the
// ordinary manager of cove (private) and dock (public), dave a member.

// privatise makes ch private again, as actor.
func (f *viaFixture) privatise(actor Principal, ch Channel) error {
	private := schema.ChannelPrivate
	_, err := f.s.ChannelSettings(f.ctx, principalActor(actor.ID), actor.ID, ch.ID, ChannelSettingsChange{Visibility: &private}, f.now)
	return err
}

func TestSelfJoinOnStanding(t *testing.T) {
	type joinCase struct {
		name    string
		profile schema.MemberProfile
		// setup readies the channel and returns it; joiner is who joins.
		setup  func(t *testing.T, f *viaFixture) Channel
		joiner func(*viaFixture) Principal
		// ctx, when set, is the join's request context (an act-as credential).
		ctx func(*viaFixture) context.Context
		// after runs once the join has been written.
		after func(t *testing.T, f *viaFixture, ch Channel)
		// wantVia is the membership's provenance; wantConfirm whether the
		// join without confirm_operator_standing is refused; wantNotice
		// whether the written join is announced to carol and audited;
		// wantIssuer the issuer it names.
		wantVia     schema.ChannelMembershipVia
		wantConfirm bool
		wantNotice  bool
		wantIssuer  func(*viaFixture) Principal
	}
	opal := func(f *viaFixture) Principal { return f.op }
	publicOnStanding := func(t *testing.T, f *viaFixture) Channel {
		mustDo(t, f.publicise(f.op, f.cove))
		return f.cove
	}
	tests := []joinCase{
		{name: "ordinary public channel", profile: schema.ProfilePrivate,
			setup:  func(*testing.T, *viaFixture) Channel { return Channel{} },
			joiner: opal, wantVia: schema.ChannelMembershipViaSelfJoin},
		{name: "public by its manager's own flip", profile: schema.ProfilePrivate,
			setup: func(t *testing.T, f *viaFixture) Channel {
				mustDo(t, f.publicise(f.owner, f.keep))
				return f.keep
			},
			joiner: opal, wantVia: schema.ChannelMembershipViaSelfJoin},
		{name: "public on standing, Private profile", profile: schema.ProfilePrivate,
			setup: publicOnStanding, joiner: opal,
			wantVia: schema.ChannelMembershipViaOperatorStanding, wantConfirm: true, wantNotice: true},
		{name: "public on standing, Community profile", profile: schema.ProfileCommunity,
			setup: publicOnStanding, joiner: opal,
			wantVia: schema.ChannelMembershipViaOperatorStanding, wantNotice: true},
		{name: "public on standing, no stored profile", profile: "",
			setup: publicOnStanding, joiner: opal,
			wantVia: schema.ChannelMembershipViaOperatorStanding, wantNotice: true},
		{name: "public on standing, owner joins", profile: schema.ProfilePrivate,
			setup: publicOnStanding, joiner: func(f *viaFixture) Principal { return f.owner },
			wantVia: schema.ChannelMembershipViaOperatorStanding, wantConfirm: true, wantNotice: true},
		// A plain member holds no standing: the join is recorded as
		// standing (the channel admitted it only so), but nobody's standing
		// was used, so it is neither confirmed nor announced.
		{name: "public on standing, plain member joins", profile: schema.ProfilePrivate,
			setup: publicOnStanding, joiner: func(f *viaFixture) Principal { return f.dave },
			wantVia: schema.ChannelMembershipViaOperatorStanding},
		// A plain member on a credential the operator issued rests on the
		// operator's standing, so the join names the issuer.
		{name: "public on standing, member on an operator's credential", profile: schema.ProfilePrivate,
			setup: publicOnStanding, joiner: func(f *viaFixture) Principal { return f.dave },
			ctx:     func(f *viaFixture) context.Context { return f.credentialCtx(f.op, f.dave) },
			wantVia: schema.ChannelMembershipViaOperatorStanding, wantConfirm: true, wantNotice: true,
			wantIssuer: opal},
		{name: "private flipped public then back", profile: schema.ProfilePrivate,
			setup: publicOnStanding, joiner: opal,
			after: func(t *testing.T, f *viaFixture, ch Channel) {
				mustDo(t, f.privatise(f.op, ch))
			},
			wantVia: schema.ChannelMembershipViaOperatorStanding, wantConfirm: true, wantNotice: true},
	}
	for _, tt := range tests {
		for _, confirm := range []bool{false, true} {
			name := tt.name
			if confirm {
				name += "/confirmed"
			}
			t.Run(name, func(t *testing.T) {
				f := newViaFixture(t)
				f.setStoredProfile(t, tt.profile)
				ch := tt.setup(t, f)
				if ch.ID == 0 {
					ch = f.dock
				}
				joiner := tt.joiner(f)
				ctx := f.ctx
				if tt.ctx != nil {
					ctx = tt.ctx(f)
				}
				addedBefore := f.auditCount(t, AuditMemberAdded)
				res, err := f.s.JoinChannelConfirmed(ctx, ch.ID, joiner.ID, confirm, f.now)
				if tt.wantConfirm && !confirm {
					if !errors.Is(err, ErrOperatorJoinNeedsConfirmation) {
						t.Fatalf("err = %v, want ErrOperatorJoinNeedsConfirmation", err)
					}
					if f.isMember(t, ch, joiner) {
						t.Error("the refused join wrote a membership")
					}
					if got := f.auditCount(t, AuditMemberAdded); got != addedBefore {
						t.Errorf("member_added rows %d -> %d, want none written", addedBefore, got)
					}
					if got := f.standingNotices(t); len(got) != 0 {
						t.Errorf("notices = %+v, want none written", got)
					}
					if got := f.auditCount(t, schema.AuditActionChannelJoinedByOperatorStanding); got != 0 {
						t.Errorf("standing audit rows = %d, want none written", got)
					}
					return
				}
				mustDo(t, err)
				if !res.Added {
					t.Fatal("join did not add the joiner")
				}
				if got := f.auditCount(t, AuditMemberAdded); got != addedBefore+1 {
					t.Errorf("member_added rows %d -> %d, want one written", addedBefore, got)
				}
				if tt.after != nil {
					tt.after(t, f, ch)
				}
				if got, _ := f.via(ch, joiner); got != tt.wantVia {
					t.Errorf("via = %q, want %q", got, tt.wantVia)
				}
				want := map[string][]standingNoticeOf{}
				var wantAudit []string
				if tt.wantNotice {
					issuer, detail := "", fmt.Sprintf("principal=%d standing=operator_standing", joiner.ID)
					if tt.wantIssuer != nil {
						issuer = tt.wantIssuer(f).Name
						detail += fmt.Sprintf(" issuer=%d", tt.wantIssuer(f).ID)
					}
					want["carol"] = []standingNoticeOf{{joiner.Name, ch.Name, joiner.Name, issuer}}
					wantAudit = []string{principalActor(joiner.ID) + " " + channelSubject(ch.ID) + " " + detail}
				}
				if got := f.standingNotices(t); !reflect.DeepEqual(got, want) {
					t.Errorf("notices = %+v, want %+v", got, want)
				}
				if got := f.standingAudit(t); !reflect.DeepEqual(got, wantAudit) {
					t.Errorf("standing audit = %q, want %q", got, wantAudit)
				}
			})
		}
	}
}

// TestSelfJoinOnStandingIdempotent: a joiner already in the channel gets
// their membership back without a confirmation, a notice or an audit row,
// as before.
func TestSelfJoinOnStandingIdempotent(t *testing.T) {
	f := newViaFixture(t)
	f.setStoredProfile(t, schema.ProfilePrivate)
	mustDo(t, f.publicise(f.op, f.cove))
	if _, err := f.s.JoinChannelConfirmed(f.ctx, f.cove.ID, f.op.ID, true, f.now); err != nil {
		t.Fatal(err)
	}
	notices, audit := f.standingNotices(t), f.standingAudit(t)
	res, err := f.s.JoinChannel(f.ctx, f.cove.ID, f.op.ID, f.now)
	mustDo(t, err)
	if res.Added {
		t.Error("the second join added the joiner again")
	}
	if got := f.standingNotices(t); !reflect.DeepEqual(got, notices) {
		t.Errorf("notices = %+v, want %+v", got, notices)
	}
	if got := f.standingAudit(t); !reflect.DeepEqual(got, audit) {
		t.Errorf("standing audit = %q, want %q", got, audit)
	}
}

// TestOwnAddOnStanding is the add routes' side of issue #3220: an operator
// makes cove, a private channel carol manages, public on standing and adds
// themselves (PUT by id, POST by id or name). On a Private-profile server the
// unconfirmed add is refused and writes nothing; the confirmed add is
// announced to carol and audited. An add of someone else into it, and an own
// add into dock, public by its own rules, are unchanged: written, and not
// announced.
func TestOwnAddOnStanding(t *testing.T) {
	type route struct {
		name string
		do   func(ctx context.Context, f *viaFixture, actor, target Principal, ch Channel, confirm bool) error
	}
	routes := []route{
		{"put", func(ctx context.Context, f *viaFixture, actor, target Principal, ch Channel, confirm bool) error {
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
	tests := []struct {
		name string
		// onStanding picks cove made public on standing; else dock.
		onStanding bool
		target     func(*viaFixture) Principal
		ctx        func(*viaFixture) context.Context
		// wantConfirm: refused unconfirmed; wantNotice: the written add is
		// announced to carol and audited, naming wantIssuer.
		wantConfirm, wantNotice bool
		wantIssuer              func(*viaFixture) Principal
	}{
		{name: "own add, public on standing", onStanding: true, target: func(f *viaFixture) Principal { return f.op }, wantConfirm: true, wantNotice: true},
		{name: "add of the credential's issuer, public on standing", onStanding: true, target: func(f *viaFixture) Principal { return f.owner },
			ctx:         func(f *viaFixture) context.Context { return f.credentialCtx(f.owner, f.op) },
			wantConfirm: true, wantNotice: true, wantIssuer: func(f *viaFixture) Principal { return f.owner }},
		{name: "add of someone else, public on standing", onStanding: true, target: func(f *viaFixture) Principal { return f.dave }},
		{name: "own add, public by its own rules", target: func(f *viaFixture) Principal { return f.op }},
	}
	for _, tt := range tests {
		for _, r := range routes {
			for _, confirm := range []bool{false, true} {
				name := tt.name + "/" + r.name
				if confirm {
					name += "/confirmed"
				}
				t.Run(name, func(t *testing.T) {
					f := newViaFixture(t)
					f.setStoredProfile(t, schema.ProfilePrivate)
					ch := f.dock
					if tt.onStanding {
						mustDo(t, f.publicise(f.op, f.cove))
						ch = f.cove
					}
					target := tt.target(f)
					ctx := f.ctx
					if tt.ctx != nil {
						ctx = tt.ctx(f)
					}
					addedBefore := f.auditCount(t, AuditMemberAdded)
					err := r.do(ctx, f, f.op, target, ch, confirm)
					if tt.wantConfirm && !confirm {
						if !errors.Is(err, ErrOperatorJoinNeedsConfirmation) {
							t.Fatalf("err = %v, want ErrOperatorJoinNeedsConfirmation", err)
						}
						if f.isMember(t, ch, target) || f.auditCount(t, AuditMemberAdded) != addedBefore ||
							len(f.standingNotices(t)) != 0 || f.auditCount(t, schema.AuditActionChannelJoinedByOperatorStanding) != 0 {
							t.Error("the refused add wrote something")
						}
						return
					}
					mustDo(t, err)
					if !f.isMember(t, ch, target) {
						t.Fatal("the add wrote no membership")
					}
					want := map[string][]standingNoticeOf{}
					var wantAudit []string
					if tt.wantNotice {
						issuer, detail := "", fmt.Sprintf("principal=%d standing=operator_standing", target.ID)
						if tt.wantIssuer != nil {
							issuer = tt.wantIssuer(f).Name
							detail += fmt.Sprintf(" issuer=%d", tt.wantIssuer(f).ID)
						}
						want["carol"] = []standingNoticeOf{{f.op.Name, ch.Name, target.Name, issuer}}
						wantAudit = []string{principalActor(f.op.ID) + " " + channelSubject(ch.ID) + " " + detail}
					}
					if got := f.standingNotices(t); !reflect.DeepEqual(got, want) {
						t.Errorf("notices = %+v, want %+v", got, want)
					}
					if got := f.standingAudit(t); !reflect.DeepEqual(got, wantAudit) {
						t.Errorf("standing audit = %q, want %q", got, wantAudit)
					}
				})
			}
		}
	}
}
