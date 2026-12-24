package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Landings on standing (Permissions V2 B6c follow-up, issue #3208): a
// member-link landing in a private channel that landingViaTx judges as
// standing is announced like an add on standing. The fixture is viaFixture's
// (see standing_notice_test.go): root the owner and ordinary manager of
// keep, opal an operator with manage_channels, carol the ordinary manager of
// cove (private) and dock (public).

// landingKind is a way a link lands someone: redeemed for an account, or
// admitting a guest through it.
type landingKind struct {
	name string
	// land lands a new person through link in ch and returns them.
	land func(t *testing.T, f *viaFixture, link schema.CreateInviteResponseV2, ch Channel) Principal
	// addedBy is what the membership records as its adder for a link by
	// maker: the maker for an account, nobody for a guest.
	addedBy func(maker Principal) int64
}

var landingKinds = []landingKind{
	{"account", func(t *testing.T, f *viaFixture, link schema.CreateInviteResponseV2, _ Channel) Principal {
		t.Helper()
		r, err := f.s.RedeemInvite(f.ctx, HashInviteCode(link.Code), "newbie", f.now)
		mustDo(t, err)
		return r.Principal
	}, func(maker Principal) int64 { return maker.ID }},
	{"guest", func(t *testing.T, f *viaFixture, link schema.CreateInviteResponseV2, ch Channel) Principal {
		t.Helper()
		g, err := f.s.CreateGuest(f.ctx, inviteSubject(link.Invite.ID), NewGuest{Origin: schema.GuestOriginInvite, InviteID: link.Invite.ID,
			InvitedBy: link.Invite.CreatedBy, Channels: []int64{ch.ID}, Idle: time.Hour, Absolute: 2 * time.Hour})
		mustDo(t, err)
		return g.Principal
	}, func(Principal) int64 { return 0 }},
}

// TestLandingStandingNotice is landing kind × link issuer: which landings
// are announced, to whom, naming whom, with which audit row; and that the
// membership each writes is what it was before the notice (the outcome is
// unchanged).
func TestLandingStandingNotice(t *testing.T) {
	type wantAudit struct {
		maker  func(*viaFixture) Principal
		issuer string // "" for none; else the detail's issuer value
	}
	tests := []struct {
		name string
		// link makes the link and returns it, its maker and the channel it
		// lands in.
		link func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel)
		via  schema.ChannelMembershipVia
		// want is the notices by recipient, with member "" standing for the
		// person landed.
		want  map[string][]standingNoticeOf
		audit *wantAudit
	}{
		{"the channel's own manager's link", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			return f.link(t, f.owner, "keep"), f.owner, f.keep
		}, schema.ChannelMembershipViaInvite, nil, nil},
		{"an operator's link to a channel they do not manage", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			return f.link(t, f.op, "cove"), f.op, f.cove
		}, schema.ChannelMembershipViaOperatorStanding,
			map[string][]standingNoticeOf{"carol": {{"opal", "cove", "", ""}}},
			&wantAudit{func(f *viaFixture) Principal { return f.op }, ""}},
		{"the owner's link to a channel they do not manage", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			return f.link(t, f.owner, "cove"), f.owner, f.cove
		}, schema.ChannelMembershipViaOperatorStanding,
			map[string][]standingNoticeOf{"carol": {{"root", "cove", "", ""}}},
			&wantAudit{func(f *viaFixture) Principal { return f.owner }, ""}},
		// opal makes bay and manages it; the link made with a credential
		// root issued is root's as well, so it lands on standing. bay has
		// no other manager, so the owners are told.
		{"a manager's link made with a credential another issued", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			bay := f.create(f.op, "bay", schema.ChannelPrivate)
			return f.linkWith(t, f.credentialCtx(f.owner, f.op), f.op, "bay"), f.op, bay
		}, schema.ChannelMembershipViaOperatorStanding,
			map[string][]standingNoticeOf{"root": {{"opal", "bay", "", "root"}}},
			&wantAudit{func(f *viaFixture) Principal { return f.op }, "root"}},
		{"the same link made with the manager's own credential", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			bay := f.create(f.op, "bay", schema.ChannelPrivate)
			return f.linkWith(t, f.credentialCtx(f.op, f.op), f.op, "bay"), f.op, bay
		}, schema.ChannelMembershipViaInvite, nil, nil},
		{"a link whose credential is unrecorded (before migration 79): no issuer named", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			link := f.link(t, f.op, "cove")
			_, err := f.s.db.Exec("UPDATE invites SET credential_issuer = NULL WHERE id = ?", link.Invite.ID)
			mustDo(t, err)
			return link, f.op, f.cove
		}, schema.ChannelMembershipViaOperatorStanding,
			map[string][]standingNoticeOf{"carol": {{"opal", "cove", "", ""}}},
			&wantAudit{func(f *viaFixture) Principal { return f.op }, ""}},
		// carol is cove's ordinary manager: her link lands on standing
		// only because its credential is unrecorded, and it is still her
		// own channel's manager's link.
		{"a pre-79 link by the channel's ordinary manager", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			link := f.legacyLink(t, f.carol, f.cove)
			return link, f.carol, f.cove
		}, schema.ChannelMembershipViaOperatorStanding, nil, nil},
		{"a link made with a credential not the maker's, issuer not on record", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			link := f.link(t, f.op, "cove")
			_, err := f.s.db.Exec("UPDATE invites SET credential_issuer = 0 WHERE id = ?", link.Invite.ID)
			mustDo(t, err)
			return link, f.op, f.cove
		}, schema.ChannelMembershipViaOperatorStanding,
			map[string][]standingNoticeOf{"carol": {{"opal", "cove", "", ""}}},
			&wantAudit{func(f *viaFixture) Principal { return f.op }, "0"}},
		{"a link to a channel public by its own rules", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			return f.link(t, f.op, "dock"), f.op, f.dock
		}, schema.ChannelMembershipViaInvite, nil, nil},
		// Public on standing: the landing is standing, but anyone may join
		// a public channel, so it is not announced.
		{"a link to a channel made public on standing", func(t *testing.T, f *viaFixture) (schema.CreateInviteResponseV2, Principal, Channel) {
			mustDo(t, f.publicise(f.op, f.cove))
			return f.link(t, f.op, "cove"), f.op, f.cove
		}, schema.ChannelMembershipViaOperatorStanding, nil, nil},
	}
	for _, tt := range tests {
		for _, k := range landingKinds {
			t.Run(tt.name+"/"+k.name, func(t *testing.T) {
				f := newViaFixture(t)
				link, maker, ch := tt.link(t, f)
				p := k.land(t, f, link, ch)

				// The membership is written as before.
				var via string
				var addedBy, canDecide, manages int64
				mustDo(t, f.s.db.QueryRow(
					"SELECT via, COALESCE(added_by, 0), can_decide, manages FROM channel_members WHERE channel_id = ? AND principal_id = ?",
					ch.ID, p.ID).Scan(&via, &addedBy, &canDecide, &manages))
				if via != string(tt.via) || addedBy != k.addedBy(maker) || canDecide != 0 || manages != 0 {
					t.Errorf("membership = via %s added_by %d can_decide %d manages %d; want via %s added_by %d, neither right",
						via, addedBy, canDecide, manages, tt.via, k.addedBy(maker))
				}

				want := map[string][]standingNoticeOf{}
				for who, ns := range tt.want {
					for _, n := range ns {
						n.member = p.Name
						want[who] = append(want[who], n)
					}
				}
				if got := f.standingNotices(t); !reflect.DeepEqual(got, want) {
					t.Errorf("notices = %+v, want %+v", got, want)
				}
				var wantRows []string
				if a := tt.audit; a != nil {
					detail := fmt.Sprintf("principal=%d standing=operator_standing", p.ID)
					switch a.issuer {
					case "":
					case "root":
						detail += fmt.Sprintf(" issuer=%d", f.owner.ID)
					default:
						detail += " issuer=" + a.issuer
					}
					wantRows = []string{principalActor(a.maker(f).ID) + " " + channelSubject(ch.ID) + " " + detail}
				}
				if got := f.standingAudit(t); !reflect.DeepEqual(got, wantRows) {
					t.Errorf("audit = %q, want %q", got, wantRows)
				}
			})
		}
	}
}

// TestLandingStandingNoticeNoInvite: a placement by no invite (the open
// guest address, open sign-up's default channels) is standing but made by
// no principal, so nobody's standing is announced, as for an add with no
// actor.
func TestLandingStandingNoticeNoInvite(t *testing.T) {
	tests := []struct {
		name string
		do   func(t *testing.T, f *viaFixture) (Channel, Principal)
	}{
		{"the open guest address into a private channel", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			g, err := f.s.CreateGuest(f.ctx, "system", NewGuest{Origin: schema.GuestOriginAddress, Channels: []int64{f.cove.ID}, Idle: time.Hour, Absolute: 2 * time.Hour})
			mustDo(t, err)
			return f.cove, g.Principal
		}},
		{"open sign-up's default channel", func(t *testing.T, f *viaFixture) (Channel, Principal) {
			legacyJoinSettings(t, f.s, schema.PutJoinSettingsRequestV1{OpenJoining: ptrMode(schema.OpenJoiningAccount), OpenChannels: &[]string{"dock"}})
			a, err := f.s.JoinAsAccount(f.ctx, "newcomer", testRecord("n"), f.now)
			mustDo(t, err)
			return f.dock, a.Principal
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			ch, p := tt.do(t, f)
			if via, _ := f.via(ch, p); via != schema.ChannelMembershipViaOperatorStanding {
				t.Errorf("via = %s, want operator_standing", via)
			}
			if got := f.standingNotices(t); len(got) != 0 {
				t.Errorf("notices = %+v, want none", got)
			}
			if got := f.standingAudit(t); len(got) != 0 {
				t.Errorf("audit = %q, want none", got)
			}
		})
	}
}

// TestLandingStandingNoticeRollback: the landing, the notice and the
// standing audit row are written together or not at all. A landing that
// fails at the notice, or at its audit row, leaves no person, no
// membership, no notice, no audit row and no spent use, and the redemption
// or admission answers the error.
func TestLandingStandingNoticeRollback(t *testing.T) {
	triggers := []struct {
		name    string
		trigger string
	}{
		{"the notice fails", `CREATE TRIGGER fail_notice BEFORE INSERT ON account_notices
			WHEN NEW.kind = 'operator_joined_by_standing' BEGIN SELECT RAISE(ABORT, 'notice refused'); END`},
		{"the audit row fails", `CREATE TRIGGER fail_audit BEFORE INSERT ON audit_events
			WHEN NEW.action = 'channel_joined_by_operator_standing' BEGIN SELECT RAISE(ABORT, 'audit refused'); END`},
	}
	lands := []struct {
		name string
		land func(f *viaFixture, link schema.CreateInviteResponseV2) error
	}{
		{"account", func(f *viaFixture, link schema.CreateInviteResponseV2) error {
			_, err := f.s.RedeemInvite(f.ctx, HashInviteCode(link.Code), "newbie", f.now)
			return err
		}},
		{"guest", func(f *viaFixture, link schema.CreateInviteResponseV2) error {
			_, err := f.s.CreateGuest(f.ctx, inviteSubject(link.Invite.ID), NewGuest{Origin: schema.GuestOriginInvite, InviteID: link.Invite.ID,
				InvitedBy: f.op.ID, Channels: []int64{f.cove.ID}, Idle: time.Hour, Absolute: 2 * time.Hour})
			return err
		}},
	}
	count := func(t *testing.T, f *viaFixture, query string, args ...any) int {
		t.Helper()
		var n int
		mustDo(t, f.s.db.QueryRow(query, args...).Scan(&n))
		return n
	}
	for _, tr := range triggers {
		for _, l := range lands {
			t.Run(tr.name+"/"+l.name, func(t *testing.T) {
				f := newViaFixture(t)
				link := f.link(t, f.op, "cove")
				before := map[string]int{}
				queries := map[string]string{
					"principals": "SELECT COUNT(*) FROM principals",
					"members":    fmt.Sprintf("SELECT COUNT(*) FROM channel_members WHERE channel_id = %d", f.cove.ID),
					"audit":      "SELECT COUNT(*) FROM audit_events",
					"notices":    "SELECT COUNT(*) FROM account_notices",
					"uses":       fmt.Sprintf("SELECT uses FROM invites WHERE id = %d", link.Invite.ID),
				}
				for k, q := range queries {
					before[k] = count(t, f, q)
				}
				_, err := f.s.db.Exec(tr.trigger)
				mustDo(t, err)
				err = l.land(f, link)
				if err == nil || !strings.Contains(err.Error(), "refused") {
					t.Fatalf("landing = %v, want the injected failure", err)
				}
				for k, q := range queries {
					if n := count(t, f, q); n != before[k] {
						t.Errorf("%s = %d, want %d: the landing outlived its notice", k, n, before[k])
					}
				}
			})
		}
	}
}

// TestLandingStandingNoticeLegacyInvite: a legacy (v1) invite a plain member
// made before #1134 used to land its joiner in the private channels the
// member is in, recorded by landingViaTx as operator_standing though no
// operator standing was used. Since issue #3213 it lands nobody there
// (legacyLandingTx), so nothing is announced; the same invite by an operator,
// or by a manager appointed on standing, lands, and is announced.
func TestLandingStandingNoticeLegacyInvite(t *testing.T) {
	tests := []struct {
		name string
		// maker returns the invite's maker, set up to make one into cove.
		maker func(t *testing.T, f *viaFixture) Principal
		want  bool
	}{
		{"a plain member of the channel", func(t *testing.T, f *viaFixture) Principal {
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
			_, err := f.s.SetMayInvite(f.ctx, "system", f.dave.ID, true)
			mustDo(t, err)
			return f.dave
		}, false},
		{"an operator who does not manage the channel", func(_ *testing.T, f *viaFixture) Principal { return f.op }, true},
		{"a manager appointed on standing", func(t *testing.T, f *viaFixture) Principal {
			// The appointment written as stored, so its own standing notice
			// is not among those this test counts.
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
			_, err := f.s.db.Exec("UPDATE channel_members SET manages = 1, manages_ordinary = 0 WHERE channel_id = ? AND principal_id = ?", f.cove.ID, f.dave.ID)
			mustDo(t, err)
			_, err = f.s.SetMayInvite(f.ctx, "system", f.dave.ID, true)
			mustDo(t, err)
			return f.dave
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			maker := tt.maker(t, f)
			// Stored as an invite from before #1134: CreateInvite now refuses
			// the plain member's (issue #3213).
			issuer := sql.NullInt64{Int64: maker.ID, Valid: true}
			code := insertLegacyInvite(t, f.s, maker, issuer, f.now, f.cove)
			r, err := f.s.RedeemInvite(f.ctx, HashInviteCode(code), "newbie", f.now)
			if !tt.want {
				// cove was its only channel, and it is dropped.
				if !errors.Is(err, ErrInviteInvalid) {
					t.Errorf("redeem = %v, want ErrInviteInvalid", err)
				}
			} else {
				mustDo(t, err)
				if via, _ := f.via(f.cove, r.Principal); via != schema.ChannelMembershipViaOperatorStanding {
					t.Errorf("via = %s, want operator_standing", via)
				}
			}
			want := map[string][]standingNoticeOf{}
			var wantRows []string
			if tt.want {
				want["carol"] = []standingNoticeOf{{maker.Name, "cove", "newbie", ""}}
				wantRows = []string{fmt.Sprintf("%s %s principal=%d standing=operator_standing", principalActor(maker.ID), channelSubject(f.cove.ID), r.Principal.ID)}
			}
			if got := f.standingNotices(t); !reflect.DeepEqual(got, want) {
				t.Errorf("notices = %+v, want %+v", got, want)
			}
			if got := f.standingAudit(t); !reflect.DeepEqual(got, wantRows) {
				t.Errorf("audit = %q, want %q", got, wantRows)
			}
		})
	}
}

// grantNotices is every operator_granted_manages_by_standing notice, by
// recipient, and grantAudit every channel_manages_granted_by_operator_standing
// row, as "actor subject detail".
func (f *viaFixture) grantNotices(t *testing.T) map[string][]standingNoticeOf {
	t.Helper()
	got := map[string][]standingNoticeOf{}
	for _, p := range []Principal{f.owner, f.op, f.carol, f.dave, f.erin, f.agent} {
		notices, err := f.s.ListAccountNotices(f.ctx, p.ID)
		mustDo(t, err)
		for _, n := range notices {
			if n.Kind != schema.AccountNoticeKindOperatorGrantedManagesByStanding {
				continue
			}
			if err := n.Validate(); err != nil {
				t.Errorf("notice to %s: %v", p.Name, err)
			}
			got[p.Name] = append(got[p.Name], standingNoticeOf{n.ByName, n.ChannelName, n.MemberName, n.IssuerName})
		}
	}
	return got
}

func (f *viaFixture) grantAudit(t *testing.T) []string {
	t.Helper()
	rows, err := f.s.db.Query("SELECT actor, subject, detail FROM audit_events WHERE action = ? ORDER BY id",
		schema.AuditActionChannelManagesGrantedByOperatorStanding)
	mustDo(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var actor, subject, detail string
		mustDo(t, rows.Scan(&actor, &subject, &detail))
		out = append(out, actor+" "+subject+" "+detail)
	}
	mustDo(t, rows.Err())
	return out
}

// TestManagesGrantStandingNotice is grant actor × channel visibility: a
// manager grant on dave, an existing member, made on standing in a private
// channel is announced and audited; the grant itself is written as before.
// Each row runs in its private channel and in a public one (dock for cove,
// whose manager may not change its settings; otherwise the same channel made
// public by its own manager first), where nothing is announced.
func TestManagesGrantStandingNotice(t *testing.T) {
	yes := boolPtr(true)
	type wantAudit struct {
		actor  func(*viaFixture) Principal
		issuer func(*viaFixture) Principal // nil: none
	}
	setManages := func(f *viaFixture, ctx func(*viaFixture) context.Context, by func(*viaFixture) Principal, ch Channel, target Principal, on bool) error {
		actor := by(f)
		_, err := f.s.SetChannelMemberManages(ctx(f), principalActor(actor.ID), ch.ID, target.ID, on, actor.ID)
		return err
	}
	plain := func(f *viaFixture) context.Context { return f.ctx }
	tests := []struct {
		name string
		// channel is the channel and its ordinary manager, who adds dave.
		channel func(f *viaFixture) (Channel, Principal)
		grant   func(f *viaFixture, ch Channel) error
		// ordinary is the stored manages_ordinary of dave after the grant.
		ordinary bool
		want     map[string][]standingNoticeOf
		audit    *wantAudit
	}{
		{"an operator", func(f *viaFixture) (Channel, Principal) { return f.cove, f.carol }, func(f *viaFixture, ch Channel) error {
			return setManages(f, plain, func(f *viaFixture) Principal { return f.op }, ch, f.dave, true)
		}, false, map[string][]standingNoticeOf{"carol": {{"opal", "cove", "dave", ""}}},
			&wantAudit{func(f *viaFixture) Principal { return f.op }, nil}},
		{"an operator by PUT on the existing member", func(f *viaFixture) (Channel, Principal) { return f.cove, f.carol }, func(f *viaFixture, ch Channel) error {
			return f.put(f.op, ch, f.dave, yes)
		}, false, map[string][]standingNoticeOf{"carol": {{"opal", "cove", "dave", ""}}},
			&wantAudit{func(f *viaFixture) Principal { return f.op }, nil}},
		{"the owner in a channel they do not manage", func(f *viaFixture) (Channel, Principal) { return f.cove, f.carol }, func(f *viaFixture, ch Channel) error {
			return setManages(f, plain, func(f *viaFixture) Principal { return f.owner }, ch, f.dave, true)
		}, false, map[string][]standingNoticeOf{"carol": {{"root", "cove", "dave", ""}}},
			&wantAudit{func(f *viaFixture) Principal { return f.owner }, nil}},
		{"the owner as the channel's ordinary manager", func(f *viaFixture) (Channel, Principal) { return f.keep, f.owner }, func(f *viaFixture, ch Channel) error {
			return setManages(f, plain, func(f *viaFixture) Principal { return f.owner }, ch, f.dave, true)
		}, true, nil, nil},
		{"the AI-admin door", func(f *viaFixture) (Channel, Principal) { return f.cove, f.carol }, func(f *viaFixture, ch Channel) error {
			return setManages(f, func(f *viaFixture) context.Context { return WithAdminDispatch(f.ctx) }, func(f *viaFixture) Principal { return f.agent }, ch, f.dave, true)
		}, false, map[string][]standingNoticeOf{"carol": {{"helper", "cove", "dave", ""}}},
			&wantAudit{func(f *viaFixture) Principal { return f.agent }, nil}},
		// opal makes and manages bay; on a credential root issued her grant
		// is root's too, so it is on standing. bay has no other manager, so
		// the owners are told.
		{"act-as: a manager on a credential the owner issued", func(f *viaFixture) (Channel, Principal) {
			return f.create(f.op, "bay", schema.ChannelPrivate), f.op
		}, func(f *viaFixture, ch Channel) error {
			return setManages(f, func(f *viaFixture) context.Context { return f.credentialCtx(f.owner, f.op) }, func(f *viaFixture) Principal { return f.op }, ch, f.dave, true)
		}, false, map[string][]standingNoticeOf{"root": {{"opal", "bay", "dave", "root"}}},
			&wantAudit{func(f *viaFixture) Principal { return f.op }, func(f *viaFixture) Principal { return f.owner }}},
		{"act-as: the same manager on their own credential", func(f *viaFixture) (Channel, Principal) {
			return f.create(f.op, "bay", schema.ChannelPrivate), f.op
		}, func(f *viaFixture, ch Channel) error {
			return setManages(f, func(f *viaFixture) context.Context { return f.credentialCtx(f.op, f.op) }, func(f *viaFixture) Principal { return f.op }, ch, f.dave, true)
		}, true, nil, nil},
		{"no principal", func(f *viaFixture) (Channel, Principal) { return f.cove, f.carol }, func(f *viaFixture, ch Channel) error {
			_, err := f.s.SetChannelMemberManages(f.ctx, "system", ch.ID, f.dave.ID, true)
			return err
		}, false, nil, nil},
	}
	for _, tt := range tests {
		for _, public := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/public=%t", tt.name, public), func(t *testing.T) {
				f := newViaFixture(t)
				ch, mgr := tt.channel(f)
				switch {
				case public && ch.ID == f.cove.ID:
					// carol may not change cove's settings; dock is hers and
					// public by its own rules.
					ch = f.dock
				case public:
					mustDo(t, f.publicise(mgr, ch))
				}
				mustDo(t, f.put(mgr, ch, f.dave, nil))
				mustDo(t, tt.grant(f, ch))

				// The grant is written as before.
				var manages, ordinary bool
				mustDo(t, f.s.db.QueryRow("SELECT manages, manages_ordinary FROM channel_members WHERE channel_id = ? AND principal_id = ?",
					ch.ID, f.dave.ID).Scan(&manages, &ordinary))
				var granted int
				mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE action = ? AND subject = ? AND detail = ?",
					AuditMemberManageGranted, channelSubject(ch.ID), memberDetail(f.dave.ID)).Scan(&granted))
				if !manages || ordinary != tt.ordinary || granted != 1 {
					t.Errorf("grant = manages %t ordinary %t, %d member_manage_granted rows; want true, %t, 1", manages, ordinary, granted, tt.ordinary)
				}

				want := map[string][]standingNoticeOf{}
				var wantRows []string
				if !public {
					if tt.want != nil {
						want = tt.want
					}
					if a := tt.audit; a != nil {
						detail := fmt.Sprintf("principal=%d standing=operator_standing", f.dave.ID)
						if a.issuer != nil {
							detail += fmt.Sprintf(" issuer=%d", a.issuer(f).ID)
						}
						wantRows = []string{principalActor(a.actor(f).ID) + " " + channelSubject(ch.ID) + " " + detail}
					}
				}
				if got := f.grantNotices(t); !reflect.DeepEqual(got, want) {
					t.Errorf("notices = %+v, want %+v", got, want)
				}
				if got := f.grantAudit(t); !reflect.DeepEqual(got, wantRows) {
					t.Errorf("audit = %q, want %q", got, wantRows)
				}
				// A grant is not announced as a join.
				if got := f.standingNotices(t); len(got) != 0 {
					t.Errorf("join notices = %+v, want none", got)
				}
			})
		}
	}
}

// TestManagesGrantStandingNoticeNotAGrant: what grants nothing announces
// nothing: a grant to a member who already manages, and a revoke.
func TestManagesGrantStandingNoticeNotAGrant(t *testing.T) {
	tests := []struct {
		name string
		on   bool
	}{
		{"a grant to an existing manager", true},
		{"a revoke", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			_, err := f.s.SetChannelMemberManages(f.ctx, principalActor(f.op.ID), f.cove.ID, f.carol.ID, tt.on, f.op.ID)
			mustDo(t, err)
			if got := f.grantNotices(t); len(got) != 0 {
				t.Errorf("notices = %+v, want none", got)
			}
			if got := f.grantAudit(t); len(got) != 0 {
				t.Errorf("audit = %q, want none", got)
			}
		})
	}
}

// TestManagesGrantStandingNoticeRollback: the grant, its
// member_manage_granted row, the notice and the standing audit row are
// written together or not at all.
func TestManagesGrantStandingNoticeRollback(t *testing.T) {
	triggers := []struct {
		name    string
		trigger string
	}{
		{"the notice fails", `CREATE TRIGGER fail_notice BEFORE INSERT ON account_notices
			WHEN NEW.kind = 'operator_granted_manages_by_standing' BEGIN SELECT RAISE(ABORT, 'notice refused'); END`},
		{"the audit row fails", `CREATE TRIGGER fail_audit BEFORE INSERT ON audit_events
			WHEN NEW.action = 'channel_manages_granted_by_operator_standing' BEGIN SELECT RAISE(ABORT, 'audit refused'); END`},
	}
	grants := []struct {
		name  string
		grant func(f *viaFixture) error
	}{
		{"SetChannelMemberManages", func(f *viaFixture) error {
			_, err := f.s.SetChannelMemberManages(f.ctx, principalActor(f.op.ID), f.cove.ID, f.dave.ID, true, f.op.ID)
			return err
		}},
		{"PUT", func(f *viaFixture) error { return f.put(f.op, f.cove, f.dave, boolPtr(true)) }},
	}
	for _, tr := range triggers {
		for _, g := range grants {
			t.Run(tr.name+"/"+g.name, func(t *testing.T) {
				f := newViaFixture(t)
				mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
				var auditBefore int
				mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM audit_events").Scan(&auditBefore))
				_, err := f.s.db.Exec(tr.trigger)
				mustDo(t, err)
				err = g.grant(f)
				if err == nil || !strings.Contains(err.Error(), "refused") {
					t.Fatalf("grant = %v, want the injected failure", err)
				}
				var manages bool
				var audit, notices int
				mustDo(t, f.s.db.QueryRow("SELECT manages FROM channel_members WHERE channel_id = ? AND principal_id = ?", f.cove.ID, f.dave.ID).Scan(&manages))
				mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM audit_events").Scan(&audit))
				mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM account_notices").Scan(&notices))
				if manages || audit != auditBefore || notices != 0 {
					t.Errorf("after the failure: manages %t, audit rows %d (want %d), notices %d; want the grant undone", manages, audit, auditBefore, notices)
				}
			})
		}
	}
}

// legacyLink is a legacy (v1) personal invite by maker into ch with its
// credential unrecorded, as one made before migration 79 is, in the shape
// the landing tables take.
func (f *viaFixture) legacyLink(t *testing.T, maker Principal, ch Channel) schema.CreateInviteResponseV2 {
	t.Helper()
	_, err := f.s.SetMayInvite(f.ctx, "system", maker.ID, true)
	mustDo(t, err)
	inv, err := f.s.CreateInvite(f.ctx, principalActor(maker.ID), maker.ID, personal(ch.Name), InviteOptions{}, f.now)
	mustDo(t, err)
	_, err = f.s.db.Exec("UPDATE invites SET credential_issuer = NULL WHERE id = ?", inv.Invite.ID)
	mustDo(t, err)
	return schema.CreateInviteResponseV2{Code: inv.Code, Invite: schema.InviteV2{ID: inv.Invite.ID, CreatedBy: maker.ID}}
}
