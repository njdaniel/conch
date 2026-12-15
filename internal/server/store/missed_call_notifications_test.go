package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Missed calls in the v2 pending feed and their push wake (issue #2240).

// missedCallFixture is a privateCallFixture whose three people have the
// policy "mentions" on their sign-ins and a Web Push registration each, and
// which records the store's post-commit call updates.
type missedCallFixture struct {
	*privateCallFixture
	mu      sync.Mutex
	updates []PrivateCallUpdate
}

func newMissedCallFixture(t *testing.T) *missedCallFixture {
	t.Helper()
	s := openTestStore(t)
	f := &missedCallFixture{privateCallFixture: newPrivateCallFixture(t, s)}
	s.OnPrivateCallUpdate(func(u PrivateCallUpdate) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.updates = append(f.updates, u)
	})
	for i, person := range []PrivateCallActor{f.a, f.b, f.c} {
		f.policy(person, schema.NotificationPolicyMentions)
		registerPush(t, s, person.CredentialID, webPushTarget(string(rune('a'+i))))
	}
	return f
}

func (f *missedCallFixture) policy(person PrivateCallActor, policy schema.NotificationPolicy) {
	f.t.Helper()
	prefs := schema.DefaultNotificationPreferences()
	prefs.Policy = policy
	if _, err := f.s.PutNotificationPreferences(context.Background(), person.CredentialID, prefs, f.now); err != nil {
		f.t.Fatal(err)
	}
}

// feed walks person's whole v2 feed at f.now from the start and returns its
// missed calls, failing on a page that does not validate or a walk that
// does not end.
func (f *missedCallFixture) feed(person PrivateCallActor) []schema.MissedCallNotificationV1 {
	f.t.Helper()
	calls, _ := f.feedAfter(person, PendingNotificationPosition{At: math.MinInt64})
	return calls
}

func (f *missedCallFixture) feedAfter(person PrivateCallActor, after PendingNotificationPosition) ([]schema.MissedCallNotificationV1, PendingNotificationPosition) {
	f.t.Helper()
	var out []schema.MissedCallNotificationV1
	for range 10 {
		page, position, err := f.s.ListPendingNotificationsV2(context.Background(),
			Reader{PrincipalID: person.PrincipalID, Scoped: true}, person.CredentialID, after, f.now)
		if err != nil {
			f.t.Fatal(err)
		}
		if position != after {
			page.Cursor = "c_signed"
		}
		if err := page.Validate(); err != nil {
			f.t.Fatalf("page: %v", err)
		}
		out = append(out, page.MissedCalls...)
		after = position
		if !page.More {
			return out, after
		}
	}
	f.t.Fatal("the feed did not end in ten pages")
	return nil, after
}

func (f *missedCallFixture) wakes(id string, revision int64) int {
	f.t.Helper()
	targets, err := f.s.MissedCallPushTargets(context.Background(), id, revision, f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(targets)
}

func (f *missedCallFixture) missedUpdates() []PrivateCallUpdate {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []PrivateCallUpdate
	for _, u := range f.updates {
		if u.State == schema.PrivateCallStateMissed {
			out = append(out, u)
		}
	}
	return out
}

// TestMissedCallEntryOnlyForMissedAttempts: exactly one entry, for the callee
// alone, per attempt that rang out; none for an answered, declined,
// cancelled, revoked or unavailable attempt.
func TestMissedCallEntryOnlyForMissedAttempts(t *testing.T) {
	tests := []struct {
		name string
		// before, when set, runs before the invite, which then need not ring.
		before func(f *missedCallFixture)
		end    func(f *missedCallFixture, c schema.PrivateCallV1)
		missed bool
	}{
		{"unavailable", func(f *missedCallFixture) {
			if _, err := f.s.SetDMPreferences(context.Background(), f.b.PrincipalID, schema.DMPreferencesV1{Accept: schema.DMAcceptNobody}, f.now); err != nil {
				f.t.Fatal(err)
			}
		}, func(f *missedCallFixture, _ schema.PrivateCallV1) {
			f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
			f.sweep()
		}, false},
		{"rang out", nil, func(f *missedCallFixture, _ schema.PrivateCallV1) {
			f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
			f.sweep()
		}, true},
		{"rang out, found by a request", nil, func(f *missedCallFixture, _ schema.PrivateCallV1) {
			f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
			if _, err := f.s.CurrentPrivateCall(context.Background(), f.b, f.clock); err != nil {
				f.t.Fatal(err)
			}
			f.sweep()
		}, true},
		{"declined", nil, func(f *missedCallFixture, c schema.PrivateCallV1) {
			f.act(c, f.b, schema.PrivateCallEventDecline, "decline")
		}, false},
		{"cancelled", nil, func(f *missedCallFixture, c schema.PrivateCallV1) {
			f.act(c, f.a, schema.PrivateCallEventCancel, "cancel")
		}, false},
		{"answered and hung up", nil, func(f *missedCallFixture, c schema.PrivateCallV1) {
			c = f.act(c, f.b, schema.PrivateCallEventAccept, "accept").Call
			f.act(c, f.a, schema.PrivateCallEventHangup, "hangup")
		}, false},
		{"answered, then the ring deadline passes", nil, func(f *missedCallFixture, c schema.PrivateCallV1) {
			f.act(c, f.b, schema.PrivateCallEventAccept, "accept")
			f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
			f.sweep()
		}, false},
		{"revoked while ringing", nil, func(f *missedCallFixture, _ schema.PrivateCallV1) {
			if _, err := f.s.SetVoiceAllowed(context.Background(), "system", 0, f.b.PrincipalID, false); err != nil {
				f.t.Fatal(err)
			}
			f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
			f.sweep()
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newMissedCallFixture(t)
			if tt.before != nil {
				tt.before(f)
			}
			c := f.invite(1, f.a, "invite").Call
			if want := schema.PrivateCallStateRinging; tt.before == nil && c.State != want {
				t.Fatalf("invite answered %s, want %s", c.State, want)
			} else if tt.before != nil && c.State != schema.PrivateCallStateUnavailable {
				t.Fatalf("invite answered %s, want unavailable", c.State)
			}
			tt.end(f, c)
			stored := f.stored(c.ID)
			got := f.feed(f.b)
			if !tt.missed {
				if len(got) != 0 {
					t.Fatalf("callee's feed holds %d missed calls, want none (state %s)", len(got), stored.State)
				}
				if n := f.wakes(c.ID, stored.Revision); n != 0 {
					t.Errorf("a %s attempt wakes %d registrations, want none", stored.State, n)
				}
				if u := f.missedUpdates(); len(u) != 0 {
					t.Errorf("updates in state missed: %+v", u)
				}
				return
			}
			if stored.State != schema.PrivateCallStateMissed {
				t.Fatalf("attempt is %s, want missed", stored.State)
			}
			if len(got) != 1 {
				t.Fatalf("callee's feed holds %d missed calls, want 1", len(got))
			}
			want := schema.MissedCallNotificationV1{
				Schema: schema.MissedCallNotificationSchemaV1, CallID: c.ID, Revision: stored.Revision,
				ConversationID: 1, CallerID: f.a.PrincipalID, CallerName: "caller0",
				MissedAt: schema.NewTimestamp(time.UnixMilli(stored.endedAt.Int64)),
			}
			if got[0] != want {
				t.Errorf("entry = %+v, want %+v", got[0], want)
			}
			// The caller and an outsider get nothing.
			if n := len(f.feed(f.a)); n != 0 {
				t.Errorf("the caller's feed holds %d missed calls", n)
			}
			if n := len(f.feed(f.c)); n != 0 {
				t.Errorf("an outsider's feed holds %d missed calls", n)
			}
			// One update in state missed, so one wake queued; it reaches
			// the callee's registration alone, and only at that revision.
			updates := f.missedUpdates()
			if len(updates) != 1 || updates[0].ID != c.ID || updates[0].Revision != stored.Revision ||
				updates[0].ConversationID != 1 || updates[0].CalleeID != f.b.PrincipalID {
				t.Fatalf("missed updates = %+v, want one for the attempt", updates)
			}
			if n := f.wakes(c.ID, stored.Revision); n != 1 {
				t.Errorf("the missed attempt wakes %d registrations, want the callee's 1", n)
			}
			if n := f.wakes(c.ID, stored.Revision+1); n != 0 {
				t.Errorf("a later revision wakes %d registrations, want none", n)
			}
			// Sweeping again changes nothing: no second entry or update.
			f.sweep()
			if n := len(f.feed(f.b)); n != 1 {
				t.Errorf("after a second sweep the feed holds %d missed calls, want 1", n)
			}
			if n := len(f.missedUpdates()); n != 1 {
				t.Errorf("after a second sweep there are %d missed updates, want 1", n)
			}
		})
	}
}

// TestMissedCallEntryWalk: the cursor moves past an entry, so one walk
// gives it once, and its position sorts it among the feed's other
// candidates; a second missed call in another conversation comes after.
func TestMissedCallEntryWalk(t *testing.T) {
	f := newMissedCallFixture(t)
	first := f.invite(1, f.a, "first").Call
	f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
	f.sweep()
	calls, position := f.feedAfter(f.b, PendingNotificationPosition{At: math.MinInt64})
	if len(calls) != 1 || calls[0].CallID != first.ID {
		t.Fatalf("first walk = %+v", calls)
	}
	if position.CallID != first.ID || position.MessageID != math.MaxInt64 || position.ConversationID != 1 {
		t.Fatalf("position after the walk = %+v", position)
	}
	if again, _ := f.feedAfter(f.b, position); len(again) != 0 {
		t.Fatalf("a walk from the cursor repeats %+v", again)
	}
	f.now = f.now.Add(time.Second)
	second := f.invite(2, f.c, "second").Call
	f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
	f.sweep()
	next, _ := f.feedAfter(f.b, position)
	if len(next) != 1 || next[0].CallID != second.ID || next[0].ConversationID != 2 {
		t.Fatalf("walk from the cursor = %+v, want only the second call", next)
	}
	if all := f.feed(f.b); len(all) != 2 || all[0].CallID != first.ID || all[1].CallID != second.ID {
		t.Fatalf("fresh walk = %+v, want both in order", all)
	}
}

// TestMissedCallEntryEnds: the entry leaves the feed (and wakes nobody) when
// the callee marks the conversation read after it, when the pending window
// has passed, and it is never given to an act-as credential or under the
// policy off.
func TestMissedCallEntryEnds(t *testing.T) {
	tests := []struct {
		name   string
		change func(f *missedCallFixture, ended int64)
	}{
		// The conversation is empty: the mark has no message to move to and
		// still records the read (read_at).
		{"marked read in an empty conversation", func(f *missedCallFixture, _ int64) {
			mark, err := f.s.MarkDMRead(context.Background(), f.b.PrincipalID, 1, 0, f.now)
			if err != nil {
				f.t.Fatal(err)
			}
			if mark.LastReadID != 0 || mark.Unread != 0 {
				f.t.Fatalf("mark = %+v", mark)
			}
		}},
		{"window passed", func(f *missedCallFixture, _ int64) {
			f.now = f.now.Add(schema.MissedCallPendingSeconds*time.Second + time.Second)
		}},
		{"policy off", func(f *missedCallFixture, _ int64) {
			f.policy(f.b, schema.NotificationPolicyOff)
		}},
		{"act-as credential", func(f *missedCallFixture, _ int64) {
			if _, err := f.s.db.Exec("UPDATE credentials SET self_made = 0 WHERE id = ?", f.b.CredentialID); err != nil {
				f.t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newMissedCallFixture(t)
			c := f.invite(1, f.a, "invite").Call
			f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
			f.sweep()
			stored := f.stored(c.ID)
			if n := len(f.feed(f.b)); n != 1 {
				t.Fatalf("before: %d missed calls, want 1", n)
			}
			tt.change(f, stored.endedAt.Int64)
			if n := len(f.feed(f.b)); n != 0 {
				t.Errorf("after: %d missed calls, want none", n)
			}
			if n := f.wakes(c.ID, stored.Revision); n != 0 {
				t.Errorf("after: the attempt wakes %d registrations, want none", n)
			}
		})
	}
}

// TestMissedCallEntryEndsInReadConversation: in a conversation already read
// to its last message, marking it read again moves neither last_read_id nor
// updated_at (the read state DMReadStateV1 reports, and so no unread change),
// and still ends the entry and its wake.
func TestMissedCallEntryEndsInReadConversation(t *testing.T) {
	ctx := context.Background()
	f := newMissedCallFixture(t)
	m, _, err := f.s.InsertDMMessage(ctx, DMPost{ConversationID: 1, AuthorID: f.a.PrincipalID, Body: "hi"}, f.now)
	if err != nil {
		t.Fatal(err)
	}
	read, err := f.s.MarkDMRead(ctx, f.b.PrincipalID, 1, m.ID, f.now)
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Minute)
	c := f.invite(1, f.a, "invite").Call
	f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
	f.sweep()
	stored := f.stored(c.ID)
	if n := len(f.feed(f.b)); n != 1 {
		t.Fatalf("before: %d missed calls, want 1", n)
	}
	f.now = f.now.Add(time.Second)
	again, changed, err := f.s.MarkDMReadFromCredential(ctx, f.b.PrincipalID, f.b.CredentialID, 1, m.ID, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	if changed || again.LastReadID != read.LastReadID || !again.UpdatedAt.Equal(read.UpdatedAt) || again.Unread != 0 {
		t.Fatalf("repeat mark = %+v (changed %t), want %+v unchanged", again, changed, read)
	}
	if n := len(f.feed(f.b)); n != 0 {
		t.Errorf("after: %d missed calls, want none", n)
	}
	if n := f.wakes(c.ID, stored.Revision); n != 0 {
		t.Errorf("after: the attempt wakes %d registrations, want none", n)
	}
	// A mark taken before the miss does not end it: only a later one does.
	g := newMissedCallFixture(t)
	if _, err := g.s.MarkDMRead(ctx, g.b.PrincipalID, 1, 0, g.now); err != nil {
		t.Fatal(err)
	}
	g.now = g.now.Add(time.Second)
	d := g.invite(1, g.a, "invite").Call
	g.now = g.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
	g.sweep()
	if n := len(g.feed(g.b)); n != 1 {
		t.Errorf("a mark from before the miss: %d missed calls, want 1", n)
	}
	if n := g.wakes(d.ID, g.stored(d.ID).Revision); n != 1 {
		t.Errorf("a mark from before the miss: %d wakes, want 1", n)
	}
}

// TestMissedCallEntryFollowsThePairCheck: on a hide-members server the
// callee knows the caller through a shared channel. While they share it the
// entry names the caller, in an empty conversation or not. Once the caller
// leaves it (and is renamed) the call history refuses the pair
// (privateCallPairTx), so there is no entry, no new name and no wake.
func TestMissedCallEntryFollowsThePairCheck(t *testing.T) {
	for _, withMessage := range []bool{false, true} {
		t.Run(fmt.Sprintf("message=%t", withMessage), func(t *testing.T) {
			ctx := context.Background()
			f := newMissedCallFixture(t)
			ch, err := f.s.CreateChannel(ctx, "shared")
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []PrivateCallActor{f.a, f.b} {
				if _, err := f.s.AddChannelMember(ctx, "system", ch.ID, p.PrincipalID, 0); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.s.db.Exec("INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES ('member', 'see_member_directory', 0, ?)", f.now.UnixMilli()); err != nil {
				t.Fatal(err)
			}
			if seeAll, err := permittedTx(ctx, f.s.db, f.b.PrincipalID, schema.PermSeeMemberDirectory); err != nil || seeAll {
				t.Fatalf("the callee sees the directory: %t, %v", seeAll, err)
			}
			if withMessage {
				if _, _, err := f.s.InsertDMMessage(ctx, DMPost{ConversationID: 1, AuthorID: f.b.PrincipalID, Body: "hi"}, f.now); err != nil {
					t.Fatal(err)
				}
			}
			c := f.invite(1, f.a, "invite").Call
			f.now = f.now.Add((schema.PrivateCallRingSeconds + 1) * time.Second)
			f.sweep()
			stored := f.stored(c.ID)
			if got := f.feed(f.b); len(got) != 1 || got[0].CallerName != "caller0" {
				t.Fatalf("while they share a channel: %+v, want one entry naming caller0", got)
			}
			if n := f.wakes(c.ID, stored.Revision); n != 1 {
				t.Fatalf("while they share a channel: %d wakes, want 1", n)
			}

			if _, err := f.s.RemoveChannelMember(ctx, "system", ch.ID, f.a.PrincipalID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.db.Exec("UPDATE principals SET name = 'renamed-after' WHERE id = ?", f.a.PrincipalID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.ListPrivateCalls(ctx, 1, f.b, "", f.now); !errors.Is(err, ErrPrivateCallPair) {
				t.Fatalf("the call history answers %v, want ErrPrivateCallPair", err)
			}
			if got := f.feed(f.b); len(got) != 0 {
				t.Errorf("after the caller left: %+v, want no entry", got)
			}
			// The refused attempt is not a candidate: the walk's position,
			// which the cursor carries, does not move onto it.
			start := PendingNotificationPosition{At: math.MinInt64}
			page, position, err := f.s.ListPendingNotificationsV2(ctx, Reader{PrincipalID: f.b.PrincipalID, Scoped: true}, f.b.CredentialID, start, f.now)
			if err != nil {
				t.Fatal(err)
			}
			if position.CallID != "" || position.At >= stored.endedAt.Int64 || page.More {
				t.Errorf("after the caller left: position %+v (more %t), want none at or past the refused attempt (ended %d)", position, page.More, stored.endedAt.Int64)
			}
			if n := f.wakes(c.ID, stored.Revision); n != 0 {
				t.Errorf("after the caller left: %d wakes, want none", n)
			}
		})
	}
}

// TestPendingPositionOrder pins Less: channel before DM before call at one
// time, DMs of a conversation before its calls, calls by id.
func TestPendingPositionOrder(t *testing.T) {
	ordered := []PendingNotificationPosition{
		{At: 1, MessageID: 900},
		{At: 2, MessageID: 5},
		{At: 2, ConversationID: 3, MessageID: 1},
		{At: 2, ConversationID: 3, MessageID: 7},
		missedCallPosition(2, 3, "AAAAAAAAAAAAAAAAAAAAAA"),
		missedCallPosition(2, 3, "BAAAAAAAAAAAAAAAAAAAAA"),
		{At: 2, ConversationID: 4, MessageID: 1},
		missedCallPosition(3, 1, "AAAAAAAAAAAAAAAAAAAAAA"),
	}
	for i, p := range ordered {
		for j, q := range ordered {
			if got := p.Less(q); got != (i < j) {
				t.Errorf("%+v.Less(%+v) = %v, want %v", p, q, got, i < j)
			}
		}
	}
}
