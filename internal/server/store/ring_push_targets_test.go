package store

import (
	"context"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Ring and end-of-ringing wakes (issue #2867): RingingCallPushTargets.

func (f *missedCallFixture) ringTargets(id string, revision int64) []PushWakeTarget {
	f.t.Helper()
	targets, err := f.s.RingingCallPushTargets(context.Background(), id, revision, f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	return targets
}

// ringWakes is the number of ring (revision 1) and end-of-ringing
// (revision 2) targets of the attempt now, failing on a target that is not
// the callee's.
func (f *missedCallFixture) ringWakes(id string) (ring, end int) {
	f.t.Helper()
	for _, revision := range []int64{RingCallRevision, RingEndCallRevision} {
		targets := f.ringTargets(id, revision)
		for _, target := range targets {
			if target.PrincipalID != f.b.PrincipalID || target.CredentialID != f.b.CredentialID {
				f.t.Errorf("revision %d wakes principal %d credential %d, want only the callee's own registration",
					revision, target.PrincipalID, target.CredentialID)
			}
		}
		if revision == RingCallRevision {
			ring = len(targets)
		} else {
			end = len(targets)
		}
	}
	return ring, end
}

// TestRingingCallPushTargetsFollowTheAttempt: a ringing attempt wakes the
// callee's registration alone for the ring, and nobody for its end until it
// has left ringing; then the ring is stale and the end wakes the callee,
// except after a timeout (the missed-call wake stands for it) and after an
// end the callee may no longer be woken for.
func TestRingingCallPushTargetsFollowTheAttempt(t *testing.T) {
	tests := []struct {
		name    string
		end     func(f *missedCallFixture, c schema.PrivateCallV1)
		wantEnd int
	}{
		{"answered on another device", func(f *missedCallFixture, c schema.PrivateCallV1) {
			f.act(c, f.b2, schema.PrivateCallEventAccept, "accept")
		}, 1},
		{"answered, then hung up", func(f *missedCallFixture, c schema.PrivateCallV1) {
			c = f.act(c, f.b2, schema.PrivateCallEventAccept, "accept").Call
			f.act(c, f.a, schema.PrivateCallEventHangup, "hangup")
		}, 1},
		{"declined", func(f *missedCallFixture, c schema.PrivateCallV1) {
			f.act(c, f.b, schema.PrivateCallEventDecline, "decline")
		}, 1},
		{"cancelled", func(f *missedCallFixture, c schema.PrivateCallV1) {
			f.act(c, f.a, schema.PrivateCallEventCancel, "cancel")
		}, 1},
		{"cancelled by the caller's revocation", func(f *missedCallFixture, _ schema.PrivateCallV1) {
			if _, err := f.s.SetVoiceAllowed(context.Background(), "system", 0, f.a.PrincipalID, false); err != nil {
				f.t.Fatal(err)
			}
			f.sweep()
		}, 1},
		{"failed by a restart", func(f *missedCallFixture, _ schema.PrivateCallV1) {
			f.restartCall()
		}, 1},
		// The callee lost voice: they cannot be called, so no wake at all.
		{"cancelled by the callee's revocation", func(f *missedCallFixture, _ schema.PrivateCallV1) {
			if _, err := f.s.SetVoiceAllowed(context.Background(), "system", 0, f.b.PrincipalID, false); err != nil {
				f.t.Fatal(err)
			}
			f.sweep()
		}, 0},
		{"cancelled by a block", func(f *missedCallFixture, _ schema.PrivateCallV1) {
			if _, _, err := f.s.PutBlock(context.Background(), f.b.PrincipalID, f.a.PrincipalID, true, f.now); err != nil {
				f.t.Fatal(err)
			}
			f.sweep()
		}, 0},
		{"timed out", func(f *missedCallFixture, _ schema.PrivateCallV1) {
			f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
			f.sweep()
		}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newMissedCallFixture(t)
			c := f.invite(1, f.a, "invite").Call
			if c.State != schema.PrivateCallStateRinging || c.Revision != RingCallRevision {
				t.Fatalf("invite answered %s at %d, want ringing at 1", c.State, c.Revision)
			}
			if ring, end := f.ringWakes(c.ID); ring != 1 || end != 0 {
				t.Fatalf("while ringing: ring %d, end %d; want 1, 0", ring, end)
			}
			tt.end(f, c)
			stored := f.stored(c.ID)
			if stored.State == schema.PrivateCallStateRinging {
				t.Fatalf("the attempt still rings")
			}
			ring, end := f.ringWakes(c.ID)
			if ring != 0 {
				t.Errorf("a stale ring (attempt %s at %d) wakes %d", stored.State, stored.Revision, ring)
			}
			if end != tt.wantEnd {
				t.Errorf("end of ringing (attempt %s at %d) wakes %d, want %d", stored.State, stored.Revision, end, tt.wantEnd)
			}
			if n := f.wakes(c.ID, stored.Revision); stored.State != schema.PrivateCallStateMissed && n != 0 {
				t.Errorf("the missed-call wake reaches %d for a %s attempt", n, stored.State)
			}
		})
	}
}

// restartCall ends every live attempt as a server restart does.
func (f *missedCallFixture) restartCall() {
	f.t.Helper()
	if err := f.s.RestartPrivateCalls(context.Background(), f.now); err != nil {
		f.t.Fatal(err)
	}
}

// TestRingingCallPushTargetsRecheckTheCallee: whatever changes while the
// attempt rings, the next ring wake (the sender asks before every attempt)
// goes to nobody the rule refuses: a block either way, a contact preference
// that refuses the caller, the policy off, an act-as or revoked credential,
// a callee who is not a human, and a conversation the callee cannot see.
func TestRingingCallPushTargetsRecheckTheCallee(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name   string
		change func(f *missedCallFixture)
	}{
		{"the callee blocks the caller", func(f *missedCallFixture) {
			if _, err := f.s.db.Exec(`INSERT INTO blocks (owner_id, blocked_id, created_at) VALUES (?, ?, ?)`,
				f.b.PrincipalID, f.a.PrincipalID, f.now.UnixMilli()); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"the caller blocks the callee", func(f *missedCallFixture) {
			if _, err := f.s.db.Exec(`INSERT INTO blocks (owner_id, blocked_id, created_at) VALUES (?, ?, ?)`,
				f.a.PrincipalID, f.b.PrincipalID, f.now.UnixMilli()); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"contact preference nobody", func(f *missedCallFixture) {
			if _, err := f.s.SetDMPreferences(ctx, f.b.PrincipalID, schema.DMPreferencesV1{Accept: schema.DMAcceptNobody}, f.now); err != nil {
				f.t.Fatal(err)
			}
		}},
		// The fixture's people share no channel.
		{"contact preference shared channel", func(f *missedCallFixture) {
			if _, err := f.s.SetDMPreferences(ctx, f.b.PrincipalID, schema.DMPreferencesV1{Accept: schema.DMAcceptSharedChannel}, f.now); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"policy off", func(f *missedCallFixture) {
			f.policy(f.b, schema.NotificationPolicyOff)
		}},
		{"act-as registration", func(f *missedCallFixture) {
			if _, err := f.s.db.Exec("UPDATE credentials SET self_made = 0 WHERE id = ?", f.b.CredentialID); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"revoked credential", func(f *missedCallFixture) {
			if _, err := f.s.db.Exec("UPDATE credentials SET revoked_at = ? WHERE id = ?", f.now.UnixMilli(), f.b.CredentialID); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"the callee is an agent", func(f *missedCallFixture) {
			if _, err := f.s.db.Exec("UPDATE principals SET kind = 'agent' WHERE id = ?", f.b.PrincipalID); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"the callee's DMs are off", func(f *missedCallFixture) {
			if _, err := f.s.SetDMAllowed(ctx, "system", 0, f.b.PrincipalID, false, f.now); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"the deadline has passed", func(f *missedCallFixture) {
			f.now = f.now.Add(schema.PrivateCallRingSeconds * time.Second)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newMissedCallFixture(t)
			c := f.invite(1, f.a, "invite").Call
			if ring, _ := f.ringWakes(c.ID); ring != 1 {
				t.Fatalf("before: ring wakes %d, want 1", ring)
			}
			tt.change(f)
			if got := f.ringTargets(c.ID, RingCallRevision); len(got) != 0 {
				t.Errorf("after: the ring wakes %d registrations, want none", len(got))
			}
		})
	}
}

// TestRingingCallPushTargetsRefuseOtherPosts: an attempt never rung, an
// unknown id, an unavailable invite and any revision but 1 or 2 wake nobody.
func TestRingingCallPushTargetsRefuseOtherPosts(t *testing.T) {
	f := newMissedCallFixture(t)
	if got := f.ringTargets(schema.NewPrivateCallID(), RingCallRevision); len(got) != 0 {
		t.Errorf("an unknown attempt wakes %d", len(got))
	}
	c := f.invite(1, f.a, "invite").Call
	for _, revision := range []int64{0, -1, 3} {
		if got := f.ringTargets(c.ID, revision); len(got) != 0 {
			t.Errorf("revision %d wakes %d", revision, len(got))
		}
	}
	f.act(c, f.a, schema.PrivateCallEventCancel, "cancel")
	if _, err := f.s.SetDMPreferences(context.Background(), f.b.PrincipalID, schema.DMPreferencesV1{Accept: schema.DMAcceptNobody}, f.now); err != nil {
		t.Fatal(err)
	}
	unavailable := f.invite(1, f.a, "again").Call
	if unavailable.State != schema.PrivateCallStateUnavailable {
		t.Fatalf("second invite is %s, want unavailable", unavailable.State)
	}
	if ring, end := f.ringWakes(unavailable.ID); ring+end != 0 {
		t.Errorf("an unavailable attempt wakes %d, %d", ring, end)
	}
}

// TestRingIsTheOnlyWayIntoRinging pins what privateCallWake relies on: an
// attempt rings only from its creation, so revision 1 is the ring and
// revision 2 its way out.
func TestRingIsTheOnlyWayIntoRinging(t *testing.T) {
	for _, row := range schema.PrivateCallTransitions {
		if row.To == schema.PrivateCallStateRinging && row.From != schema.PrivateCallFromNone {
			t.Errorf("%s --%s--> ringing: ringing is entered after creation", row.From, row.Event)
		}
		if row.From == schema.PrivateCallFromNone && row.To != schema.PrivateCallStateRinging && !row.To.Terminal() {
			t.Errorf("creation by %s enters %s, neither ringing nor terminal", row.Event, row.To)
		}
	}
}
