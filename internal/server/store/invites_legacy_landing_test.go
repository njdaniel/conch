package store

import (
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// insertLegacyInvite stores a personal v1 invite by maker naming channels, as
// one made before #1134 retired them is stored, and returns its code. It
// writes the row directly: CreateInvite now refuses a private channel its
// maker does not manage (issue #3213), and an invite already outstanding was
// never asked. issuer is its credential_issuer; NULL is an invite made
// before migration 80.
func insertLegacyInvite(t *testing.T, s *Store, maker Principal, issuer sql.NullInt64, now time.Time, channels ...Channel) string {
	t.Helper()
	code, err := NewInviteCode()
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.db.Exec(
		`INSERT INTO invites (kind, code_hash, created_by, created_at, expires_at, max_uses, voice, may_invite, credential_lifetime_ms, join_as, credential_issuer)
		 VALUES ('personal', ?, ?, ?, ?, 1, 0, 0, ?, 'account', ?)`,
		HashInviteCode(code), maker.ID, now.UnixMilli(), now.Add(24*time.Hour).UnixMilli(), (24 * time.Hour).Milliseconds(), issuer)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range channels {
		if _, err := s.db.Exec("INSERT INTO invite_channels (invite_id, channel_id) VALUES (?, ?)", id, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	return code
}

// A legacy v1 invite lands its joiner in a private channel only while its
// maker, at the redemption, holds manage_channels or manages that channel
// (issue #3213): the rule a new member link's landing is judged by, what its
// maker may do now. Its public channels the maker is in, and the default
// channels, are landed as before. Each dropped channel is named on the
// invite_redeemed row with why.
func TestLegacyInviteLandsOnlyWhereItsMakerStands(t *testing.T) {
	type world struct {
		f      *viaFixture
		plaza  Channel // public default channel
		issuer sql.NullInt64
	}
	own := func(p Principal) sql.NullInt64 { return sql.NullInt64{Int64: p.ID, Valid: true} }
	tests := []struct {
		name string
		// setup prepares the world and returns the invite's maker.
		setup func(t *testing.T, w *world) Principal
		// before runs between making the invite and redeeming it.
		before func(t *testing.T, w *world)
		// lands are the joiner's channels, by name; dropped the
		// dropped_why entries, as name:reason.
		lands   []string
		dropped []string
		// namesPlaza: the invite names the default channel plaza too.
		namesPlaza bool
	}{
		{
			name: "a plain member of the private channel",
			setup: func(t *testing.T, w *world) Principal {
				mustDo(t, w.f.put(w.f.carol, w.f.cove, w.f.dave, nil))
				mustDo(t, w.f.put(w.f.carol, w.f.dock, w.f.dave, nil))
				w.issuer = own(w.f.dave)
				return w.f.dave
			},
			lands:   []string{"dock", "plaza"},
			dropped: []string{"cove:" + dropNotManager, "keep:" + dropNotMember},
		},
		{
			name: "an ordinary manager of the private channel",
			setup: func(_ *testing.T, w *world) Principal {
				w.issuer = own(w.f.carol)
				return w.f.carol
			},
			lands:   []string{"cove", "dock", "plaza"},
			dropped: []string{"keep:" + dropNotMember},
		},
		{
			name: "an operator on standing, in none of the channels",
			setup: func(_ *testing.T, w *world) Principal {
				w.issuer = own(w.f.op)
				return w.f.op
			},
			lands: []string{"cove", "dock", "keep", "plaza"},
		},
		{
			name: "the owner, in keep only",
			setup: func(_ *testing.T, w *world) Principal {
				w.issuer = own(w.f.owner)
				return w.f.owner
			},
			lands: []string{"cove", "dock", "keep", "plaza"},
		},
		{
			name: "a plain member, naming a default channel they are not in",
			setup: func(t *testing.T, w *world) Principal {
				mustDo(t, w.f.put(w.f.carol, w.f.cove, w.f.dave, nil))
				mustDo(t, w.f.put(w.f.carol, w.f.dock, w.f.dave, nil))
				w.issuer = own(w.f.dave)
				return w.f.dave
			},
			// plaza is not the maker's to grant, but the joiner lands in it
			// as a default, so the audit row does not call it dropped.
			namesPlaza: true,
			lands:      []string{"dock", "plaza"},
			dropped:    []string{"cove:" + dropNotManager, "keep:" + dropNotMember},
		},
		{
			name: "a manager appointed on standing",
			setup: func(t *testing.T, w *world) Principal {
				yes := true
				mustDo(t, w.f.put(w.f.op, w.f.cove, w.f.dave, &yes))
				mustDo(t, w.f.put(w.f.carol, w.f.dock, w.f.dave, nil))
				w.issuer = own(w.f.dave)
				return w.f.dave
			},
			lands:   []string{"cove", "dock", "plaza"},
			dropped: []string{"keep:" + dropNotMember},
		},
		{
			name: "a pre-migration invite with no issuer, by the channel's manager",
			setup: func(_ *testing.T, w *world) Principal {
				return w.f.carol // issuer left NULL
			},
			lands:   []string{"cove", "dock", "plaza"},
			dropped: []string{"keep:" + dropNotMember},
		},
		{
			name: "a pre-migration invite with no issuer, by a plain member",
			setup: func(t *testing.T, w *world) Principal {
				mustDo(t, w.f.put(w.f.carol, w.f.cove, w.f.dave, nil))
				mustDo(t, w.f.put(w.f.carol, w.f.dock, w.f.dave, nil))
				return w.f.dave // issuer left NULL
			},
			lands:   []string{"dock", "plaza"},
			dropped: []string{"cove:" + dropNotManager, "keep:" + dropNotMember},
		},
		{
			name: "a manager who lost the role before the redemption",
			setup: func(t *testing.T, w *world) Principal {
				yes := true
				mustDo(t, w.f.put(w.f.op, w.f.cove, w.f.dave, &yes))
				mustDo(t, w.f.put(w.f.carol, w.f.dock, w.f.dave, nil))
				w.issuer = own(w.f.dave)
				return w.f.dave
			},
			before: func(t *testing.T, w *world) {
				no := false
				mustDo(t, w.f.put(w.f.op, w.f.cove, w.f.dave, &no))
			},
			lands:   []string{"dock", "plaza"},
			dropped: []string{"cove:" + dropNotManager, "keep:" + dropNotMember},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			w := &world{f: f, plaza: f.create(f.owner, "plaza", schema.ChannelPublic)}
			if _, err := f.s.db.Exec("UPDATE channels SET is_default = 1 WHERE id = ?", w.plaza.ID); err != nil {
				t.Fatal(err)
			}
			maker := tt.setup(t, w)
			// A member's personal invite stands behind make_member_links,
			// held with the may_invite brake on.
			_, err := f.s.SetMayInvite(f.ctx, "system", maker.ID, true)
			mustDo(t, err)
			named := []Channel{f.cove, f.dock, f.keep}
			if tt.namesPlaza {
				named = append(named, w.plaza)
			}
			code := insertLegacyInvite(t, f.s, maker, w.issuer, f.now, named...)
			if tt.before != nil {
				tt.before(t, w)
			}
			r, err := f.s.RedeemInvite(f.ctx, HashInviteCode(code), "newbie", f.now)
			mustDo(t, err)

			byID := map[int64]string{}
			for _, c := range []Channel{f.cove, f.dock, f.keep, w.plaza} {
				byID[c.ID] = c.Name
			}
			rows, err := f.s.db.Query("SELECT channel_id FROM channel_members WHERE principal_id = ?", r.Principal.ID)
			mustDo(t, err)
			got := []string{}
			for rows.Next() {
				var id int64
				mustDo(t, rows.Scan(&id))
				got = append(got, byID[id])
			}
			mustDo(t, rows.Err())
			_ = rows.Close()
			slices.Sort(got)
			if !slices.Equal(got, tt.lands) {
				t.Errorf("joiner lands in %v, want %v", got, tt.lands)
			}

			wantWhy := make([]string, len(tt.dropped))
			wantIDs := make([]int64, len(tt.dropped))
			for i, d := range tt.dropped {
				name, reason, _ := strings.Cut(d, ":")
				for id, n := range byID {
					if n == name {
						wantIDs[i] = id
						wantWhy[i] = strconv.FormatInt(id, 10) + ":" + reason
					}
				}
			}
			slices.Sort(wantIDs)
			gotIDs := slices.Clone(r.DroppedChannels)
			slices.Sort(gotIDs)
			if !slices.Equal(gotIDs, wantIDs) {
				t.Errorf("DroppedChannels = %v, want %v", gotIDs, wantIDs)
			}
			var detail string
			mustDo(t, f.s.db.QueryRow("SELECT detail FROM audit_events WHERE action = ? AND subject = ?",
				AuditInviteRedeemed, inviteSubject(r.Principal.InviteID)).Scan(&detail))
			if len(tt.dropped) == 0 {
				if !strings.HasSuffix(detail, " dropped_channels=none") {
					t.Errorf("invite_redeemed detail = %q, want dropped_channels=none and no dropped_why", detail)
				}
			} else {
				_, why, ok := strings.Cut(detail, " dropped_why=")
				gotWhy := strings.Split(why, ",")
				slices.Sort(gotWhy)
				slices.Sort(wantWhy)
				if !ok || !slices.Equal(gotWhy, wantWhy) {
					t.Errorf("invite_redeemed detail = %q, want dropped_why %v", detail, wantWhy)
				}
			}
		})
	}
}

// CreateInvite judges a v1 invite's channels by the rule its redemption
// applies (issue #3213, legacyLandingTx): without manage_channels the maker
// must be in each channel, and manage each private one. It has no route
// caller (#1134); the rule keeps it from making an invite redemption would
// not honour.
func TestCreateInviteRefusesAnUnmanagedPrivateChannel(t *testing.T) {
	tests := []struct {
		name    string
		maker   func(t *testing.T, f *viaFixture) Principal
		channel func(f *viaFixture) Channel
		want    error
	}{
		{"a plain member, a private channel", func(t *testing.T, f *viaFixture) Principal {
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
			return f.dave
		}, func(f *viaFixture) Channel { return f.cove }, ErrInviteGrantExceedsInviter},
		{"a plain member, a public channel", func(t *testing.T, f *viaFixture) Principal {
			mustDo(t, f.put(f.carol, f.dock, f.dave, nil))
			return f.dave
		}, func(f *viaFixture) Channel { return f.dock }, nil},
		{"a plain member, a private channel they are not in", func(_ *testing.T, f *viaFixture) Principal {
			return f.dave
		}, func(f *viaFixture) Channel { return f.keep }, ErrInviteGrantExceedsInviter},
		{"the private channel's manager", func(_ *testing.T, f *viaFixture) Principal {
			return f.carol
		}, func(f *viaFixture) Channel { return f.cove }, nil},
		{"an operator, in none of them", func(_ *testing.T, f *viaFixture) Principal {
			return f.op
		}, func(f *viaFixture) Channel { return f.keep }, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			maker := tt.maker(t, f)
			_, err := f.s.SetMayInvite(f.ctx, "system", maker.ID, true)
			mustDo(t, err)
			_, err = f.s.CreateInvite(f.ctx, principalActor(maker.ID), maker.ID, personal(tt.channel(f).Name), InviteOptions{}, f.now)
			if tt.want == nil && err != nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("CreateInvite = %v, want %v", err, tt.want)
			}
		})
	}
}
