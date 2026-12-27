package store

import (
	"errors"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// Checks that keep a write on operator standing from passing for an ordinary
// one, found untested by the alpha.34 audit (issue #3421). The fixture is
// viaFixture's.

// TestDefaultMarkKeepsVisibilityProvenance: marking a channel default never
// makes its visibility ordinary (issue #3147). A private channel it turns
// public is public on standing, whoever marks it, so a self-join there is
// judged as standing; a public one keeps what it was.
func TestDefaultMarkKeepsVisibilityProvenance(t *testing.T) {
	tests := []struct {
		name     string
		channel  func(t *testing.T, f *viaFixture) Channel
		actor    func(*viaFixture) Principal
		ordinary bool
		via      schema.ChannelMembershipVia
	}{
		{"private, an operator marks it", func(_ *testing.T, f *viaFixture) Channel { return f.cove },
			func(f *viaFixture) Principal { return f.op }, false, schema.ChannelMembershipViaOperatorStanding},
		{"private, its own manager marks it", func(_ *testing.T, f *viaFixture) Channel { return f.keep },
			func(f *viaFixture) Principal { return f.owner }, false, schema.ChannelMembershipViaOperatorStanding},
		{"public by its own rules", func(_ *testing.T, f *viaFixture) Channel { return f.dock },
			func(f *viaFixture) Principal { return f.op }, true, schema.ChannelMembershipViaSelfJoin},
		{"public on standing", func(t *testing.T, f *viaFixture) Channel {
			mustDo(t, f.publicise(f.op, f.cove))
			return f.cove
		}, func(f *viaFixture) Principal { return f.op }, false, schema.ChannelMembershipViaOperatorStanding},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			ch := tt.channel(t, f)
			_, err := setDefaultChannelTx(f.ctx, f.s.db, ch.ID, true, tt.actor(f).ID)
			mustDo(t, err)
			var visibility string
			var ordinary bool
			mustDo(t, f.s.db.QueryRow("SELECT visibility, visibility_ordinary FROM channels WHERE id = ?", ch.ID).Scan(&visibility, &ordinary))
			if visibility != string(schema.ChannelPublic) || ordinary != tt.ordinary {
				t.Errorf("after the mark: visibility %s, ordinary %t; want public, %t", visibility, ordinary, tt.ordinary)
			}
			mustDo(t, f.join(f.ctx, ch, f.erin))
			if via, _ := f.via(ch, f.erin); via != tt.via {
				t.Errorf("a self-join's via = %s, want %s", via, tt.via)
			}
		})
	}
}

// TestUnreadableProfileRefusesOwnJoin: when the stored member profile cannot
// be read, an own join on standing is refused with that error, and not let
// through as on a server without a profile (issue #3160).
func TestUnreadableProfileRefusesOwnJoin(t *testing.T) {
	routes := []struct {
		name string
		join func(f *viaFixture, ch Channel) error
	}{
		{"put", func(f *viaFixture, ch Channel) error { return f.put(f.op, ch, f.op, nil) }},
		{"add by name", func(f *viaFixture, ch Channel) error {
			_, _, err := f.s.AddChannelMemberByName(f.ctx, principalActor(f.op.ID), ch.ID, f.op.ID, f.op.Name)
			return err
		}},
		{"self-join of a channel public on standing", func(f *viaFixture, ch Channel) error {
			if err := f.publicise(f.op, ch); err != nil {
				return err
			}
			return f.join(f.ctx, ch, f.op)
		}},
	}
	for _, r := range routes {
		for _, readable := range []bool{true, false} {
			name := r.name + "/unreadable"
			if readable {
				name = r.name + "/readable" // the control: the route joins
			}
			t.Run(name, func(t *testing.T) {
				f := newViaFixture(t)
				f.setStoredProfile(t, schema.ProfileCommunity)
				if !readable {
					// A value this build does not know, which the table's
					// CHECK refuses: a database changed by hand.
					_, err := f.s.db.Exec(`DROP TABLE member_profile`)
					mustDo(t, err)
					_, err = f.s.db.Exec(`CREATE TABLE member_profile (id INTEGER PRIMARY KEY, profile TEXT NOT NULL, set_by INTEGER, set_at INTEGER NOT NULL)`)
					mustDo(t, err)
					_, err = f.s.db.Exec(`INSERT INTO member_profile (id, profile, set_by, set_at) VALUES (1, 'secret-club', NULL, 1)`)
					mustDo(t, err)
				}
				err := r.join(f, f.cove)
				if readable {
					mustDo(t, err)
				} else if err == nil || errors.Is(err, ErrOperatorJoinNeedsConfirmation) {
					t.Errorf("err = %v, want the unreadable profile's", err)
				}
				if got := f.isMember(t, f.cove, f.op); got != readable {
					t.Errorf("member = %t, want %t", got, readable)
				}
			})
		}
	}
}

// TestManagerAddedOnStandingIsNotOrdinary: a manager whose own membership was
// written on standing is not an ordinary manager, though the grant was made
// by the channel's own (issue #3147): what they add is on standing, and what
// they would grant is too. The same person added by the channel's manager is
// one.
func TestManagerAddedOnStandingIsNotOrdinary(t *testing.T) {
	tests := []struct {
		name string
		// adder adds dave to keep; root, keep's own manager, makes dave a
		// manager there.
		adder func(*viaFixture) Principal
		want  schema.ChannelMembershipVia
	}{
		{"added on standing", func(f *viaFixture) Principal { return f.op }, schema.ChannelMembershipViaOperatorStanding},
		{"added by the channel's manager", func(f *viaFixture) Principal { return f.owner }, schema.ChannelMembershipViaAdded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			mustDo(t, f.put(tt.adder(f), f.keep, f.dave, nil))
			mustDo(t, f.put(f.owner, f.keep, f.dave, boolPtr(true)))
			// The precondition: only the membership's via tells the two apart.
			if via, ordinary := f.via(f.keep, f.dave); via != tt.want || !ordinary {
				t.Fatalf("dave = via %s, manages_ordinary %t; want %s, true", via, ordinary, tt.want)
			}
			if ok, err := ordinaryManagerTx(f.ctx, f.s.db, f.keep.ID, f.dave.ID); err != nil || ok != tt.want.Ordinary() {
				t.Errorf("ordinary manager = %t, %v; want %t", ok, err, tt.want.Ordinary())
			}
			mustDo(t, f.put(f.dave, f.keep, f.erin, nil))
			if via, _ := f.via(f.keep, f.erin); via != tt.want {
				t.Errorf("dave's add is recorded %s, want %s", via, tt.want)
			}
		})
	}
}
