package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

func (f *banFixture) mute(actor, target string) (bool, error) {
	return f.s.MuteInVoice(f.ctx, principalActor(f.ids[actor]), f.ch.ID, f.ids[target], f.ids[actor])
}

func (f *banFixture) unmute(actor, target string) (bool, error) {
	return f.s.UnmuteInVoice(f.ctx, principalActor(f.ids[actor]), f.ch.ID, f.ids[target], f.ids[actor])
}

func voiceMuted(t *testing.T, s *Store, channelID, principalID int64) bool {
	t.Helper()
	ok, err := s.VoiceMuted(context.Background(), channelID, principalID)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := s.VoiceMutedIn(context.Background(), channelID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(ids, principalID) != ok {
		t.Errorf("VoiceMuted(%d) = %v, but VoiceMutedIn = %v", principalID, ok, ids)
	}
	return ok
}

// muteRows is every voice_server_* row as "actor action subject detail".
func muteRows(t *testing.T, s *Store) []string {
	t.Helper()
	evs, err := s.ListAuditEvents(context.Background(), 0, 100000)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range evs {
		if e.Action == schema.AuditActionVoiceServerMuted || e.Action == schema.AuditActionVoiceServerUnmuted {
			out = append(out, fmt.Sprintf("%s %s %s %s", e.Actor, e.Action, e.Subject, e.Detail))
		}
	}
	return out
}

// TestVoiceMuteStanding: who mutes and unmutes whom in an ordinary channel
// (docs/design/moderation.md §12.2). The standing is judged before the target
// is looked at; nobody but an owner or a holder of manage_channels lifts their
// own, muted or not; a refusal writes nothing.
func TestVoiceMuteStanding(t *testing.T) {
	standing := map[string]bool{"root": true, "opr": true, "oprMem": true, "owner2": true, "mgr": true, "mgr2": true,
		"plain": false, "appr": false, "away": false, "guest": false, "robo": false}
	member := []string{"owner2", "oprMem", "mgr", "mgr2", "plain", "appr", "robo", "guest"}
	f := newBanFixture(t)
	for actor, may := range standing {
		for target := range f.ids {
			t.Run(actor+" on "+target, func(t *testing.T) {
				var want, wantLift error
				switch {
				case !may:
					want, wantLift = ErrManagerRefused, ErrManagerRefused
				case !slices.Contains(member, target):
					want, wantLift = ErrPrincipalNotFound, ErrPrincipalNotFound
				case actor == target && actor != "oprMem" && actor != "owner2":
					wantLift = ErrOwnVoiceMute
				}
				before := len(muteRows(t, f.s))
				// Lifting nothing answers as lifting something would.
				if changed, err := f.unmute(actor, target); changed || !errors.Is(err, wantLift) || (err == nil) != (wantLift == nil) {
					t.Fatalf("lift of no mute = %v, %v, want no change and %v", changed, err, wantLift)
				}
				changed, err := f.mute(actor, target)
				if !errors.Is(err, want) || (err == nil) != (want == nil) || changed != (want == nil) {
					t.Fatalf("mute = %v, %v, want %v", changed, err, want)
				}
				if got := voiceMuted(t, f.s, f.ch.ID, f.ids[target]); got != (want == nil) {
					t.Fatalf("muted = %v after %v", got, err)
				}
				if want != nil {
					if n := len(muteRows(t, f.s)); n != before {
						t.Errorf("a refusal wrote %d rows", n-before)
					}
					return
				}
				if again, err := f.mute(actor, target); again || err != nil {
					t.Errorf("a repeat = %v, %v, want no change", again, err)
				}
				lifted, err := f.unmute(actor, target)
				if !errors.Is(err, wantLift) || (err == nil) != (wantLift == nil) || lifted != (wantLift == nil) {
					t.Errorf("lift = %v, %v, want %v", lifted, err, wantLift)
				}
				if wantLift != nil {
					// Any other moderator lifts it.
					if lifted, err := f.unmute("root", target); !lifted || err != nil {
						t.Errorf("the owner's lift = %v, %v", lifted, err)
					}
				}
				rows := muteRows(t, f.s)[before:]
				lifter := actor
				if wantLift != nil {
					lifter = "root"
				}
				ends := fmt.Sprintf("channel:%d principal=%d", f.ch.ID, f.ids[target])
				if wantRows := []string{
					principalActor(f.ids[actor]) + " voice_server_muted " + ends,
					principalActor(f.ids[lifter]) + " voice_server_unmuted " + ends,
				}; !slices.Equal(rows, wantRows) {
					t.Errorf("audit rows = %q, want %q", rows, wantRows)
				}
			})
		}
	}
}

// TestVoiceMuteRefusesAgents: an agent mutes nobody, not even one that is an
// administrator with manage_channels, who may remove a person from voice.
func TestVoiceMuteRefusesAgents(t *testing.T) {
	f := newBanFixture(t)
	desk, err := f.s.CreateChannel(f.ctx, "desk")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"robo", "opr"} {
		if _, err := f.s.AddChannelMember(f.ctx, "system", desk.ID, f.ids[name], 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.SetChannelMemberCanDecide(f.ctx, "system", desk.ID, f.ids["robo"], false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.PutAgentManifest(f.ctx, "system", f.ids["robo"], schema.PutAgentManifestRequestV1{
		DisplayName: "robo", Tier: schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityAdminAct, schema.CapabilityMessagesRead},
		Channels:     []schema.ChannelGrant{{ChannelID: desk.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}}},
		Permissions:  []schema.Permission{schema.PermManageChannels},
		Admin:        &schema.AgentAdminV1{ApprovalChannelID: desk.ID},
	}); err != nil {
		t.Fatal(err)
	}
	f.ctx = WithAdminDispatch(f.ctx)
	if err := f.s.CheckVoiceModerator(f.ctx, f.ch.ID, f.ids["robo"], f.ids["plain"]); err != nil {
		t.Fatalf("the agent has no standing at all: %v", err)
	}
	if _, err := f.mute("robo", "plain"); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("mute = %v, want ErrManagerRefused", err)
	}
	if _, err := f.mute("root", "plain"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.unmute("robo", "plain"); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("lift = %v, want ErrManagerRefused", err)
	}
	if _, _, err := f.s.ListVoiceMutes(f.ctx, f.ch.ID, f.ids["robo"], 0, 10); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("list = %v, want ErrManagerRefused", err)
	}
}

// TestVoiceMuteUnknownChannel, and with authentication off, where there is no
// actor.
func TestVoiceMuteUnknownChannel(t *testing.T) {
	f := newBanFixture(t)
	for _, actor := range []int64{0, f.ids["root"], f.ids["plain"]} {
		if _, err := f.s.MuteInVoice(f.ctx, "system", 987654, f.ids["plain"], actor); !errors.Is(err, ErrNotFound) {
			t.Errorf("mute by %d = %v, want ErrNotFound", actor, err)
		}
		if _, err := f.s.UnmuteInVoice(f.ctx, "system", 987654, f.ids["plain"], actor); !errors.Is(err, ErrNotFound) {
			t.Errorf("lift by %d = %v, want ErrNotFound", actor, err)
		}
	}
	if changed, err := f.s.MuteInVoice(f.ctx, "system", f.ch.ID, f.ids["plain"], 0); !changed || err != nil {
		t.Fatalf("mute with authentication off = %v, %v", changed, err)
	}
	mutes, more, err := f.s.ListVoiceMutes(f.ctx, f.ch.ID, 0, 0, 10)
	if err != nil || more || len(mutes) != 1 || mutes[0].CreatedBy != 0 || mutes[0].Name != "plain" {
		t.Errorf("list = %+v, %v, %v", mutes, more, err)
	}
	if changed, err := f.s.UnmuteInVoice(f.ctx, "system", f.ch.ID, f.ids["plain"], 0); !changed || err != nil {
		t.Errorf("lift with authentication off = %v, %v", changed, err)
	}
}

// TestVoiceMuteIsOfTheChannel: a mute outlives leaving, a removal, a ban and
// an archive, holds in one channel only, and goes with a hidden account.
func TestVoiceMuteIsOfTheChannel(t *testing.T) {
	f := newBanFixture(t)
	other, err := f.s.CreateChannel(f.ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	plain := f.ids["plain"]
	if _, err := f.s.AddChannelMember(f.ctx, "system", other.ID, plain, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.mute("mgr", "plain"); err != nil {
		t.Fatal(err)
	}
	first, _, err := f.s.ListVoiceMutes(f.ctx, f.ch.ID, f.ids["mgr"], 0, 10)
	if err != nil || len(first) != 1 {
		t.Fatalf("list = %+v, %v", first, err)
	}
	if voiceMuted(t, f.s, other.ID, plain) {
		t.Error("muted in another channel")
	}
	back := func() error {
		_, err := f.s.AddChannelMember(f.ctx, "system", f.ch.ID, plain, 0)
		return err
	}
	archive := func(on bool) error {
		_, err := f.s.ChannelSettings(f.ctx, "system", f.ids["root"], f.ch.ID, ChannelSettingsChange{Archived: &on}, time.Now())
		return err
	}
	for _, tt := range []struct {
		name     string
		do, undo func() error
		member   bool
	}{
		{"removed", func() error { _, err := f.s.RemoveChannelMember(f.ctx, "system", f.ch.ID, plain); return err }, back, false},
		{"banned", func() error { _, err := f.ban("root", "plain"); return err }, func() error {
			if _, err := f.unban("root", "plain"); err != nil {
				return err
			}
			return back()
		}, false},
		{"archived", func() error { return archive(true) },
			func() error { return archive(false) }, true},
	} {
		if err := tt.do(); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if !voiceMuted(t, f.s, f.ch.ID, plain) {
			t.Errorf("%s: the mute is gone", tt.name)
		}
		if !tt.member {
			if list, _, err := f.s.ListVoiceMutes(f.ctx, f.ch.ID, f.ids["mgr"], 0, 10); err != nil || len(list) != 0 {
				t.Errorf("%s: list = %+v, %v, want nobody who is not a member", tt.name, list, err)
			}
			if _, err := f.unmute("mgr", "plain"); !errors.Is(err, ErrPrincipalNotFound) {
				t.Errorf("%s: lift = %v, want ErrPrincipalNotFound", tt.name, err)
			}
		}
		if err := tt.undo(); err != nil {
			t.Fatalf("%s, undone: %v", tt.name, err)
		}
		if list, _, err := f.s.ListVoiceMutes(f.ctx, f.ch.ID, f.ids["mgr"], 0, 10); err != nil || !slices.Equal(list, first) {
			t.Errorf("%s: list afterwards = %+v, %v, want %+v", tt.name, list, err, first)
		}
	}
	before := len(muteRows(t, f.s))
	if _, err := f.s.HidePrincipal(f.ctx, principalActor(f.ids["root"]), plain, HideOptions{}); err != nil {
		t.Fatal(err)
	}
	if voiceMuted(t, f.s, f.ch.ID, plain) {
		t.Error("a hidden account's mute stays")
	}
	if rows, want := muteRows(t, f.s)[before:], fmt.Sprintf("%s voice_server_unmuted channel:%d principal=%d", principalActor(f.ids["root"]), f.ch.ID, plain); !slices.Equal(rows, []string{want}) {
		t.Errorf("rows for the hidden account = %q, want %q", rows, want)
	}
}

// TestVoiceMuteFailsWithItsAuditRow: the row and its audit row stand or fall
// together, for the mute and for the lift.
func TestVoiceMuteFailsWithItsAuditRow(t *testing.T) {
	f := newBanFixture(t)
	refuse := func(action string) {
		t.Helper()
		if _, err := f.s.db.Exec(`CREATE TRIGGER no_audit BEFORE INSERT ON audit_events WHEN NEW.action = '` + action + `' BEGIN SELECT RAISE(ABORT, 'no audit'); END`); err != nil { // #nosec G202 -- a constant of the test
			t.Fatal(err)
		}
	}
	refuse(schema.AuditActionVoiceServerMuted)
	if changed, err := f.mute("mgr", "plain"); err == nil || changed || voiceMuted(t, f.s, f.ch.ID, f.ids["plain"]) {
		t.Errorf("a mute that could not be audited = %v, %v", changed, err)
	}
	if _, err := f.s.db.Exec("DROP TRIGGER no_audit"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.mute("mgr", "plain"); err != nil {
		t.Fatal(err)
	}
	refuse(schema.AuditActionVoiceServerUnmuted)
	if changed, err := f.unmute("mgr", "plain"); err == nil || changed || !voiceMuted(t, f.s, f.ch.ID, f.ids["plain"]) {
		t.Errorf("a lift that could not be audited = %v, %v", changed, err)
	}
}

// TestListVoiceMutesPages: every page in order of id, more on every page but
// the last, and a manager told no name they may not know.
func TestListVoiceMutesPages(t *testing.T) {
	f := newRoomFixture(t)
	f.setCell(schema.PermissionRoleMember, schema.PermSeeMemberDirectory, false)
	room := f.room(f.alice, "a room", f.bob)
	want := []int64{f.alice.ID, f.bob.ID}
	for i := range 5 {
		p, err := f.s.CreatePrincipal(f.ctx, PrincipalHuman, fmt.Sprintf("extra%d", i))
		if err != nil {
			t.Fatal(err)
		}
		f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, p.ID, 0))
		want = append(want, p.ID)
	}
	slices.Sort(want)
	for _, id := range want {
		f.must(f.s.MuteInVoice(f.ctx, principalActor(f.op.ID), room.ID, id, f.op.ID))
	}
	// Two at a time, and all of them exactly.
	for _, limit := range []int{2, len(want)} {
		var got []int64
		after := int64(0)
		for {
			page, more, err := f.s.ListVoiceMutes(f.ctx, room.ID, f.op.ID, after, limit)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range page {
				if m.CreatedBy != f.op.ID || time.Since(m.CreatedAt) > time.Hour || m.Name == "" {
					t.Errorf("row = %+v", m)
				}
				got = append(got, m.PrincipalID)
				after = m.PrincipalID
			}
			if more != (len(got) < len(want)) {
				t.Fatalf("more = %v after %d of %d", more, len(got), len(want))
			}
			if !more {
				break
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("pages of %d = %v, want %v", limit, got, want)
		}
	}
	// The lobby's manager knows alice and bob from the lobby, and nobody else.
	page, _, err := f.s.ListVoiceMutes(f.ctx, room.ID, f.mgr.ID, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range page {
		name := fmt.Sprintf("hidden-%d", m.PrincipalID)
		switch m.PrincipalID {
		case f.alice.ID:
			name = f.alice.Name
		case f.bob.ID:
			name = f.bob.Name
		}
		if m.Name != name {
			t.Errorf("the lobby's manager is told %q for %d, want %q", m.Name, m.PrincipalID, name)
		}
	}
	if _, _, err := f.s.ListVoiceMutes(f.ctx, room.ID, f.bob.ID, 0, 200); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("list for a plain member = %v, want ErrManagerRefused", err)
	}
}

// TestVoiceMuteInTemporaryRooms: the room's owner and a manager of its lobby
// mute there, neither of them an owner of the server or a holder of
// manage_channels, and whoever the owner is now decides, not who made the mute
// (§12.2). The room's end ends its mutes, and a ban from the lobby leaves them
// for a return.
func TestVoiceMuteInTemporaryRooms(t *testing.T) {
	f := newRoomFixture(t)
	room := f.room(f.alice, "a room", f.bob, f.opr, f.op)
	mute := func(by, whom Principal) error {
		_, err := f.s.MuteInVoice(f.ctx, principalActor(by.ID), room.ID, whom.ID, by.ID)
		return err
	}
	lift := func(by, whom Principal) error {
		_, err := f.s.UnmuteInVoice(f.ctx, principalActor(by.ID), room.ID, whom.ID, by.ID)
		return err
	}
	for _, tt := range []struct {
		name     string
		by, whom Principal
		mute     error
		lift     error
	}{
		{"its owner, a member", f.alice, f.bob, nil, nil},
		{"its owner, themselves", f.alice, f.alice, nil, ErrOwnVoiceMute},
		{"its owner, an operator", f.alice, f.opr, ErrManagerRefused, nil},
		{"its owner, an owner of the server", f.alice, f.op, ErrManagerRefused, nil},
		{"the lobby's manager, a member", f.mgr, f.bob, nil, nil},
		{"the lobby's manager, its owner", f.mgr, f.alice, nil, nil},
		{"the lobby's manager, an operator", f.mgr, f.opr, ErrManagerRefused, nil},
		{"the lobby's manager, themselves, not in it", f.mgr, f.mgr, ErrPrincipalNotFound, ErrPrincipalNotFound},
		{"an operator, an owner of the server", f.opr, f.op, nil, nil},
		{"an operator, themselves", f.opr, f.opr, nil, nil},
		{"a member, its owner", f.bob, f.alice, ErrManagerRefused, ErrManagerRefused},
		{"a member, themselves", f.bob, f.bob, ErrManagerRefused, ErrManagerRefused},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := mute(tt.by, tt.whom); !errors.Is(err, tt.mute) || (err == nil) != (tt.mute == nil) {
				t.Errorf("mute = %v, want %v", err, tt.mute)
			}
			if err := lift(tt.by, tt.whom); !errors.Is(err, tt.lift) || (err == nil) != (tt.lift == nil) {
				t.Errorf("lift = %v, want %v", err, tt.lift)
			}
			// Nothing is left for the next row.
			if tt.lift != nil && tt.mute == nil {
				f.must(nil, lift(f.op, tt.whom))
			}
		})
	}

	f.must(nil, mute(f.mgr, f.alice))
	f.must(nil, mute(f.alice, f.bob))
	// The room passes from alice to bob: he may lift what she made, but not his
	// own mute, and she has no standing left.
	voicesOf(f.s).joined(room, f.bob)
	if change, ok, err := f.s.PassOnTemporaryRoom(f.ctx, room.ID, f.alice.ID, f.now, away); err != nil || !ok || change.To != f.bob.ID {
		t.Fatalf("pass on = %+v, %t, %v", change, ok, err)
	}
	if !voiceMuted(t, f.s, room.ID, f.bob.ID) {
		t.Error("the new owner's mute ended with the change of owner")
	}
	if err := lift(f.alice, f.alice); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("the former owner's lift = %v, want ErrManagerRefused", err)
	}
	if err := lift(f.bob, f.bob); !errors.Is(err, ErrOwnVoiceMute) {
		t.Errorf("the new owner's lift of his own = %v, want ErrOwnVoiceMute", err)
	}
	if err := lift(f.bob, f.alice); err != nil {
		t.Errorf("the new owner's lift of hers = %v", err)
	}
	// A ban from the lobby takes alice out of the room too; her mute waits.
	f.must(nil, mute(f.mgr, f.alice))
	f.must(f.s.BanChannelMember(f.ctx, principalActor(f.op.ID), f.lobby.ID, f.alice.ID, f.op.ID))
	if err := lift(f.bob, f.alice); !errors.Is(err, ErrPrincipalNotFound) {
		t.Errorf("lift of somebody banned from the lobby = %v, want ErrPrincipalNotFound", err)
	}
	if !voiceMuted(t, f.s, room.ID, f.alice.ID) {
		t.Error("a ban from the lobby ended the mute")
	}

	before := len(muteRows(t, f.s))
	other := f.room(f.mgr, "another", f.bob)
	f.must(f.s.MuteInVoice(f.ctx, principalActor(f.mgr.ID), other.ID, f.bob.ID, f.mgr.ID))
	f.close(room)
	for _, p := range []Principal{f.alice, f.bob} {
		if voiceMuted(t, f.s, room.ID, p.ID) {
			t.Errorf("%s is muted in a closed room", p.Name)
		}
	}
	if !voiceMuted(t, f.s, other.ID, f.bob.ID) {
		t.Error("closing one room ended a mute in another")
	}
	want := []string{fmt.Sprintf("%s voice_server_muted channel:%d principal=%d", principalActor(f.mgr.ID), other.ID, f.bob.ID)}
	ids := []int64{f.alice.ID, f.bob.ID}
	slices.Sort(ids)
	for _, id := range ids {
		want = append(want, fmt.Sprintf("%s voice_server_unmuted channel:%d principal=%d", principalActor(f.op.ID), room.ID, id))
	}
	if got := muteRows(t, f.s)[before:]; !slices.Equal(got, want) {
		t.Errorf("rows of the close = %q, want %q", got, want)
	}
	if err := mute(f.op, f.bob); !errors.Is(err, ErrPrincipalNotFound) {
		t.Errorf("mute in a closed room = %v, want ErrPrincipalNotFound", err)
	}
}
