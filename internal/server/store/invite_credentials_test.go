package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// colleagueOf makes operator name, and the context in which they use a
// credential issuer made for them.
func colleagueOf(t *testing.T, s *Store, owner, issuer int64, name string) (context.Context, Principal) {
	t.Helper()
	ctx := context.Background()
	p, err := s.CreatePrincipal(ctx, PrincipalHuman, name)
	mustDo(t, err)
	_, err = s.SetRole(ctx, principalActor(owner), owner, p.ID, RoleOperator, nil)
	mustDo(t, err)
	c, _, err := s.CreateCredential(ctx, principalActor(issuer), p.ID, "for them", nil)
	mustDo(t, err)
	return WithActingCredential(ctx, c.ID), p
}

// inviteOf has maker, acting with acting (0: a session of their own), make a
// member link.
func (f *linkFixture) inviteOf(t *testing.T, maker, acting int64, req schema.CreateInviteRequestV2) madeLink {
	t.Helper()
	req.Kind = schema.InviteKindMember
	l, err := f.s.CreateMemberLink(f.acting(t, maker, acting), principalActor(maker), maker, req, InviteOptions{}, f.now)
	mustDo(t, err)
	return madeLink{l.Invite.ID, HashInviteCode(l.Code)}
}

// legacyOf is inviteOf for an invite of before member links, to channel scope.
func (f *linkFixture) legacyOf(t *testing.T, maker, acting int64, kind schema.InviteKind) madeLink {
	t.Helper()
	l, err := f.s.CreateInvite(f.acting(t, maker, acting), principalActor(maker), maker,
		schema.CreateInviteRequestV1{Kind: kind, Channels: []string{f.scope.Name}}, InviteOptions{}, f.now)
	mustDo(t, err)
	return madeLink{l.Invite.ID, HashInviteCode(l.Code)}
}

// join uses invite l as a new person named name.
func (f *linkFixture) join(l madeLink, name string) (RedeemedInvite, error) {
	return f.s.RedeemInviteWithPassword(context.Background(), l.hash, name, testPasswordRecord, f.now)
}

func (f *linkFixture) openInvites(t *testing.T) []int64 {
	t.Helper()
	return f.ids(t, "SELECT id FROM invites WHERE closed_at IS NULL ORDER BY id")
}

// issuerOfInvite is invite id's credential_issuer, -1 for NULL.
func (f *linkFixture) issuerOfInvite(t *testing.T, id int64) int64 {
	t.Helper()
	return f.ids(t, "SELECT COALESCE(credential_issuer, -1) FROM invites WHERE id = ?", id)[0]
}

// inviteEnding is one way a person's invites end, and how the person gets
// their standing back.
type inviteEnding struct {
	name, reason string
	do, undo     func(f *linkFixture) error
	// keepsOwn: op's own invites that a member could hold stay.
	keepsOwn bool
}

func inviteEndings() []inviteEnding {
	ctx := context.Background()
	enable := func(f *linkFixture) error {
		_, err := f.s.EnablePrincipal(ctx, f.ownerA, f.op.ID)
		return err
	}
	role := func(r Role) func(f *linkFixture) error {
		return func(f *linkFixture) error {
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op.ID, r, nil)
			return err
		}
	}
	demote := func(may bool) func(f *linkFixture) error {
		return func(f *linkFixture) error {
			if _, err := f.s.SetMayInvite(ctx, f.ownerA, f.op.ID, may); err != nil {
				return err
			}
			return role(RoleMember)(f)
		}
	}
	return []inviteEnding{
		{"disable", InviteCloseCreatorDisabled, func(f *linkFixture) error {
			_, err := f.s.DisablePrincipal(ctx, f.ownerA, f.op.ID)
			return err
		}, enable, false},
		{"hide", InviteCloseCreatorDisabled, func(f *linkFixture) error {
			_, err := f.s.HidePrincipal(ctx, f.ownerA, f.op.ID, HideOptions{})
			return err
		}, enable, false},
		{"demotion, may invite", InviteClosePermissionRevoked, demote(true), role(RoleOperator), true},
		{"demotion, may not invite", InviteClosePermissionRevoked, demote(false), role(RoleOperator), false},
		{"sweep", InviteCloseIssuedRevoked, func(f *linkFixture) error {
			_, err := f.s.RevokeIssued(ctx, f.ownerA, f.owner.ID, f.op.ID)
			return err
		}, func(*linkFixture) error { return nil }, false},
	}
}

// TestOpenInvitesEndWithTheirMakers: a disable, a hide, a demotion and the
// owner's sweep each close every open invite op stands behind, whatever its
// kind, expiry and channels and whoever made the last step, with one audit row
// each, and no other (issue #3556). So do op's own, except that a demotion
// leaves the ones a member who may invite could hold (issue #1165). None that
// closed comes back with op's standing, and whoever joined before stays.
func TestOpenInvitesEndWithTheirMakers(t *testing.T) {
	ctx := context.Background()
	three, one := int64(3), int64(1)
	never := schema.CreateInviteRequestV2{NeverExpires: true, LandingChannels: []string{"d"}}
	plain := schema.CreateInviteRequestV2{}
	for _, tt := range inviteEndings() {
		t.Run(tt.name, func(t *testing.T) {
			f := newLinkFixture(t)
			xena := f.operator(t, "xena")
			yes := true
			for _, p := range []Principal{f.op2, f.yuri, xena} {
				_, err := f.s.PutChannelMember(ctx, "system", f.d.ID, p.ID, f.op.ID, nil, &yes)
				mustDo(t, err)
			}
			// ops is a credential op made for op2; behindTwo and behindOwner
			// have op and one more person behind them.
			ops := f.issue(t, f.op.ID, 0, f.op2.ID)
			behindTwo := f.issue(t, f.op2.ID, ops, xena.ID)
			behindOwner := f.issue(t, f.op.ID, f.issue(t, f.owner.ID, 0, f.op.ID), xena.ID)

			// Not op's: yuri's, op2's from a session of their own, xena's with
			// yuri and an owner behind it, yuri's with one owner and with two,
			// and op's that are closed or used up already.
			others := []madeLink{
				f.inviteOf(t, f.yuri.ID, 0, never),
				f.inviteOf(t, f.op2.ID, 0, never),
				f.legacyOf(t, f.op2.ID, 0, schema.InviteKindOpen),
				f.inviteOf(t, xena.ID, f.issue(t, f.yuri.ID, f.issue(t, f.owner.ID, 0, f.yuri.ID), xena.ID), never),
				f.inviteOf(t, f.yuri.ID, f.issue(t, f.owner.ID, 0, f.yuri.ID), never),
				f.inviteOf(t, f.yuri.ID, f.issue(t, f.owner.ID, f.issue(t, f.owner2.ID, 0, f.owner.ID), f.yuri.ID), plain),
			}
			usedUp := f.inviteOf(t, f.op2.ID, ops, schema.CreateInviteRequestV2{MaxUses: &one})
			_, err := f.join(usedUp, "gail")
			mustDo(t, err)
			_, err = f.s.CloseInvite(ctx, f.ownerA, f.owner.ID, f.inviteOf(t, f.op.ID, 0, plain).id, f.now)
			mustDo(t, err)
			stay := f.openInvites(t)
			own := []madeLink{
				f.inviteOf(t, f.op.ID, 0, plain),
				f.legacyOf(t, f.op.ID, 0, schema.InviteKindPersonal),
			}

			partly := f.inviteOf(t, f.op2.ID, ops, schema.CreateInviteRequestV2{MaxUses: &three})
			erin, err := f.join(partly, "erin")
			mustDo(t, err)
			lost := f.issue(t, f.op.ID, 0, f.op2.ID)
			gone := []madeLink{
				partly,
				f.inviteOf(t, f.op.ID, 0, never),
				f.legacyOf(t, f.op.ID, 0, schema.InviteKindOpen),
				f.inviteOf(t, f.op2.ID, ops, never),
				f.inviteOf(t, f.op2.ID, ops, plain),
				f.legacyOf(t, f.op2.ID, ops, schema.InviteKindPersonal),
				f.legacyOf(t, f.op2.ID, ops, schema.InviteKindOpen),
				f.inviteOf(t, f.op2.ID, f.rotate(t, f.op2.ID, ops, ops), plain),
				f.inviteOf(t, xena.ID, behindTwo, never),
				f.legacyOf(t, xena.ID, behindTwo, schema.InviteKindPersonal),
				f.inviteOf(t, xena.ID, behindOwner, never),
				f.legacyOf(t, xena.ID, behindOwner, schema.InviteKindOpen),
				f.inviteOf(t, f.op2.ID, lost, plain),
			}
			mustDo(t, f.s.RevokeCredential(ctx, f.ownerA, lost))
			if tt.keepsOwn {
				others = append(others, own...)
				stay = append(stay, own[0].id, own[1].id)
			} else {
				gone = append(gone, own...)
			}
			for i, want := range map[int]int64{1: f.op.ID, 3: f.op.ID, 8: 0, 10: 0} {
				if got := f.issuerOfInvite(t, gone[i].id); got != want {
					t.Fatalf("invite %d: credential_issuer = %d, want %d", gone[i].id, got, want)
				}
			}

			since, err := f.s.LastAuditID(ctx)
			mustDo(t, err)
			mustDo(t, tt.do(f))

			if got := f.openInvites(t); !slices.Equal(got, stay) {
				t.Errorf("open invites = %v, want %v", got, stay)
			}
			events, err := f.s.ListAuditEvents(ctx, since, 1000)
			mustDo(t, err)
			rows, want := map[string]int{}, map[string]int{}
			for _, e := range events {
				if e.Action == AuditInviteClosed {
					_, reason, _ := strings.Cut(e.Detail, " reason=")
					rows[e.Actor+" "+e.Subject+" "+reason]++
				}
				if e.Action == AuditIssuedRevokedAll && !strings.HasSuffix(e.Detail, fmt.Sprintf(" invites=%d", len(gone))) {
					t.Errorf("issued_revoked_all = %q, want %d invites", e.Detail, len(gone))
				}
			}
			for _, l := range gone {
				want[f.ownerA+" "+inviteSubject(l.id)+" "+tt.reason]++
			}
			if fmt.Sprint(rows) != fmt.Sprint(want) {
				t.Errorf("invite_closed rows = %v, want %v", rows, want)
			}

			mustDo(t, tt.undo(f))
			for i, l := range gone {
				if _, err := f.join(l, fmt.Sprintf("late-%d", i)); !errors.Is(err, ErrInviteInvalid) {
					t.Errorf("invite %d redeemed afterwards = %v, want ErrInviteInvalid", l.id, err)
				}
				if _, err := f.s.PreviewMemberLink(ctx, l.hash, f.now); !errors.Is(err, ErrInviteInvalid) {
					t.Errorf("invite %d previewed as v2 = %v, want ErrInviteInvalid", l.id, err)
				}
				if _, err := f.s.PreviewInvite(ctx, l.hash, f.now); !errors.Is(err, ErrInviteInvalid) {
					t.Errorf("invite %d previewed as v1 = %v, want ErrInviteInvalid", l.id, err)
				}
			}
			for i, l := range others {
				if _, err := f.join(l, fmt.Sprintf("welcome-%d", i)); err != nil {
					t.Errorf("somebody else's invite %d = %v, want it to work", l.id, err)
				}
			}
			p, err := f.s.PrincipalByID(ctx, erin.Principal.ID)
			mustDo(t, err)
			if p.DisabledAt != nil || !slices.Contains(f.liveCredentials(t), erin.Credential.ID) {
				t.Error("erin, who joined before, lost her account or her sign-in")
			}
		})
	}
}

// The demotion's answer counts the invites the person made, which is what the
// field says; the others have their audit rows.
func TestDemotionCountsOnlyTheirOwnInvites(t *testing.T) {
	ctx := context.Background()
	f := newLinkFixture(t)
	f.inviteOf(t, f.op.ID, 0, schema.CreateInviteRequestV2{NeverExpires: true})
	f.inviteOf(t, f.op2.ID, f.issue(t, f.op.ID, 0, f.op2.ID), schema.CreateInviteRequestV2{})
	r, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op.ID, RoleMember, nil)
	mustDo(t, err)
	if r.InvitesClosed != 1 || len(f.openInvites(t)) != 0 {
		t.Errorf("InvitesClosed = %d with %v open, want 1 and none", r.InvitesClosed, f.openInvites(t))
	}
}

// An owner stands behind an invite only by making it, as for sign-in links: a
// disabled owner's credentials for others end nothing. A demoted one is an
// owner no longer.
func TestOwnersInvites(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		do      func(f *linkFixture) error
		through bool
	}{
		{"disabled", func(f *linkFixture) error {
			_, err := f.s.DisablePrincipal(ctx, f.ownerA, f.owner2.ID)
			return err
		}, false},
		{"demoted to member", func(f *linkFixture) error {
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.owner2.ID, RoleMember, nil)
			return err
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newLinkFixture(t)
			yuris := f.issue(t, f.owner2.ID, 0, f.yuri.ID)
			f.inviteOf(t, f.yuri.ID, 0, schema.CreateInviteRequestV2{})
			stay := f.openInvites(t)
			f.inviteOf(t, f.yuri.ID, yuris, schema.CreateInviteRequestV2{})
			f.inviteOf(t, f.op2.ID, f.issue(t, f.yuri.ID, yuris, f.op2.ID), schema.CreateInviteRequestV2{})
			if !tt.through {
				stay = f.openInvites(t)
			}
			f.inviteOf(t, f.owner2.ID, 0, schema.CreateInviteRequestV2{NeverExpires: true})
			mustDo(t, tt.do(f))
			if got := f.openInvites(t); !slices.Equal(got, stay) {
				t.Errorf("open invites = %v, want %v", got, stay)
			}
		})
	}
}

// TestInviteWithoutAChain: an invite whose chain is not on record stays open
// when somebody who may stand behind it ends, and closes with its own maker.
// Whoever the walk still finds before the gap counts.
func TestInviteWithoutAChain(t *testing.T) {
	ctx := context.Background()
	disable := func(t *testing.T, f *linkFixture, id int64) {
		t.Helper()
		_, err := f.s.DisablePrincipal(ctx, f.ownerA, id)
		mustDo(t, err)
	}
	for _, tt := range []struct {
		name string
		// spoil takes the record away; first is op's credential for op2, last
		// op2's for xena, which the invite was made with.
		spoil func(f *linkFixture, t *testing.T, invite, first, last int64)
		// closes says whether ending op2, the nearest, and op, further back,
		// closes it.
		op2, op bool
	}{
		{"as recorded", func(*linkFixture, *testing.T, int64, int64, int64) {}, true, true},
		{"0 with nothing recorded: from before", func(f *linkFixture, t *testing.T, invite, _, _ int64) {
			f.mustExec(t, "DELETE FROM invite_credentials WHERE invite_id = ?", invite)
		}, false, false},
		{"no issuer recorded", func(f *linkFixture, t *testing.T, invite, _, _ int64) {
			f.mustExec(t, "DELETE FROM invite_credentials WHERE invite_id = ?", invite)
			f.mustExec(t, "UPDATE invites SET credential_issuer = NULL WHERE id = ?", invite)
		}, false, false},
		{"the credential is gone", func(f *linkFixture, t *testing.T, _, _, last int64) {
			f.mustExec(t, "DELETE FROM credentials WHERE id = ?", last)
		}, false, false},
		{"a gap behind the nearest", func(f *linkFixture, t *testing.T, _, first, _ int64) {
			f.mustExec(t, "DELETE FROM credentials WHERE id = ?", first)
		}, true, false},
	} {
		for who, closes := range map[string]bool{"op2": tt.op2, "op": tt.op, "xena": true} {
			t.Run(tt.name+"/"+who, func(t *testing.T) {
				f := newLinkFixture(t)
				xena := f.operator(t, "xena")
				first := f.issue(t, f.op.ID, 0, f.op2.ID)
				last := f.issue(t, f.op2.ID, first, xena.ID)
				l := f.inviteOf(t, xena.ID, last, schema.CreateInviteRequestV2{NeverExpires: true})
				tt.spoil(f, t, l.id, first, last)
				disable(t, f, map[string]int64{"op2": f.op2.ID, "op": f.op.ID, "xena": xena.ID}[who])
				if open := f.openInvites(t); (len(open) == 0) != closes {
					t.Errorf("open invites = %v, want closed = %v", open, closes)
				}
			})
		}
	}
}

// TestJoinWhileTheInvitesMakerEnds: a redemption and the end of a person
// behind the invite serialize on the write lock, so the redemption either came
// first, and the joiner stays, or is refused.
func TestJoinWhileTheInvitesMakerEnds(t *testing.T) {
	for _, end := range inviteEndings() {
		if end.name == "hide" || end.name == "demotion, may not invite" {
			continue // the disable's and the other demotion's step
		}
		for _, behind := range []string{"made by op", "with op's credential", "with op and op2 behind it"} {
			for _, order := range []string{"joined first", "ended first", "at once"} {
				t.Run(end.name+"/"+behind+"/"+order, func(t *testing.T) {
					f := newLinkFixture(t)
					maker, acting := f.op.ID, int64(0)
					if behind != "made by op" {
						maker, acting = f.op2.ID, f.issue(t, f.op.ID, 0, f.op2.ID)
					}
					if behind == "with op and op2 behind it" {
						maker, acting = f.yuri.ID, f.issue(t, f.op2.ID, acting, f.yuri.ID)
					}
					l := f.inviteOf(t, maker, acting, schema.CreateInviteRequestV2{NeverExpires: true})
					var r RedeemedInvite
					var joinErr, endErr error
					join := func() { r, joinErr = f.join(l, "erin") }
					switch order {
					case "joined first":
						join()
						endErr = end.do(f)
						mustDo(t, joinErr)
					case "ended first":
						endErr = end.do(f)
						join()
						if joinErr == nil {
							t.Error("the invite still worked")
						}
					default:
						var wg sync.WaitGroup
						wg.Add(2)
						go func() { defer wg.Done(); join() }()
						go func() { defer wg.Done(); endErr = end.do(f) }()
						wg.Wait()
					}
					mustDo(t, endErr)
					if joinErr != nil && !errors.Is(joinErr, ErrInviteInvalid) {
						t.Fatal(joinErr)
					}
					if len(f.openInvites(t)) != 0 {
						t.Error("the invite is still open")
					}
					// The close's row says how many came first.
					e, err := f.s.LastAuditEvent(context.Background(), AuditInviteClosed)
					mustDo(t, err)
					uses := 0
					if joinErr == nil {
						uses = 1
					}
					if !strings.Contains(e.Detail, fmt.Sprintf(" uses=%d ", uses)) {
						t.Errorf("invite_closed = %q, joined = %v", e.Detail, joinErr)
					}
					if got := slices.Contains(f.liveCredentials(t), r.Credential.ID); got != (joinErr == nil) {
						t.Errorf("joined = %v, but the joiner's sign-in is live: %v", joinErr, got)
					}
				})
			}
		}
	}
}

// TestEveryInviteRecordsItsCredential is the source check behind "a new
// invite's 0 has a row": each file that inserts an invite records what it was
// made with as often.
func TestEveryInviteRecordsItsCredential(t *testing.T) {
	files, err := filepath.Glob("*.go")
	mustDo(t, err)
	insert := regexp.MustCompile(`INSERT INTO invites \(`)
	got := map[string][2]int{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file) // #nosec G304 -- a source file of this package, from the glob above
		mustDo(t, err)
		if n := len(insert.FindAll(src, -1)); n > 0 {
			got[file] = [2]int{n, strings.Count(string(src), "recordInviteCredentialTx(ctx, tx, ")}
		}
	}
	want := map[string][2]int{"invites.go": {1, 1}, "invites_v2.go": {1, 1}, "member_link_requests.go": {1, 1}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("inserts and records by file = %v, want %v", got, want)
	}
}

// The upgrade leaves the invites it finds as they are: one whose single issuer
// is on record closes with them, one that says 0 does not.
func TestInviteCredentialsMigration(t *testing.T) {
	ctx := context.Background()
	at := slices.IndexFunc(namedMigrations, func(m migration) bool { return m.name == "invite_credentials" }) + 1
	if at == 0 {
		t.Fatal("no migration is named invite_credentials")
	}
	s, _ := migrateTo(t, at-1, []string{
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(1, 'human', 'owner', 'owner', 'owner', 'operator', 1, 1, 0, 1),
			(2, 'human', 'op', 'op', 'op', 'operator', 0, 1, 1, 2),
			(3, 'human', 'wren', 'wren', 'wren', 'operator', 0, 1, 1, 2)`,
		fmt.Sprintf(`INSERT INTO invites (id, kind, code_hash, created_by, created_at, expires_at, voice, may_invite, credential_lifetime_ms, join_as, link, credential_issuer) VALUES
			(10, 'open', 'h10', 3, 3, %[1]d, 0, 0, 1000, 'account', 'member', 2),
			(11, 'open', 'h11', 3, 3, %[1]d, 0, 0, 1000, 'account', 'member', 0),
			(12, 'open', 'h12', 3, 3, %[1]d, 0, 0, 1000, 'account', 'member', NULL)`, schema.NoExpiryMillis),
	})
	open := func() []int64 {
		t.Helper()
		list, err := s.ListInvites(ctx, InviteFilter{State: InviteStateOpen}, time.Now())
		mustDo(t, err)
		out := []int64{}
		for _, inv := range list {
			out = append(out, inv.ID)
		}
		slices.Sort(out)
		return out
	}
	_, err := s.DisablePrincipal(ctx, "system", 2)
	mustDo(t, err)
	if got := open(); !slices.Equal(got, []int64{11, 12}) {
		t.Errorf("open after op's disable = %v, want 11 and 12", got)
	}
	_, err = s.DisablePrincipal(ctx, "system", 3)
	mustDo(t, err)
	if got := open(); len(got) != 0 {
		t.Errorf("open after their maker's disable = %v, want none", got)
	}
}
