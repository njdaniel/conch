package store

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Memberships written on operator standing (Permissions V2 B6c, issue
// #3158). The fixture is viaFixture's: root the owner (an ordinary manager
// of keep), opal an operator with manage_channels, carol the ordinary
// manager of cove (private) and dock (public), dave and erin members, helper
// the granted agent (the AI-admin door). bare is a private channel nobody
// manages.

// standingNoticeOf is a notice as the tests compare it.
type standingNoticeOf struct{ by, channel, member, issuer string }

// standingNotices is every operator_joined_by_standing notice, by recipient.
func (f *viaFixture) standingNotices(t *testing.T) map[string][]standingNoticeOf {
	t.Helper()
	got := map[string][]standingNoticeOf{}
	for _, p := range []Principal{f.owner, f.op, f.carol, f.dave, f.erin, f.agent} {
		notices, err := f.s.ListAccountNotices(f.ctx, p.ID)
		mustDo(t, err)
		for _, n := range notices {
			if n.Kind != schema.AccountNoticeKindOperatorJoinedByStanding {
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

// standingAudit is every channel_joined_by_operator_standing row, as
// "actor subject detail".
func (f *viaFixture) standingAudit(t *testing.T) []string {
	t.Helper()
	rows, err := f.s.db.Query("SELECT actor, subject, detail FROM audit_events WHERE action = ? ORDER BY id",
		schema.AuditActionChannelJoinedByOperatorStanding)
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

func (f *viaFixture) bare(t *testing.T) Channel {
	t.Helper()
	ch, err := f.s.CreateUnownedChannel(f.ctx, "system", "bare", schema.ChannelPrivate)
	mustDo(t, err)
	return ch
}

// TestStandingNotice is the notice and its audit row over the actor (an
// operator, an owner, a manager, the AI-admin door, act-as, no principal),
// the channel's visibility and whether it has a manager.
func TestStandingNotice(t *testing.T) {
	yes := boolPtr(true)
	type audit struct {
		actor   func(*viaFixture) Principal
		channel func(*viaFixture) string
		member  func(*viaFixture) Principal
		issuer  func(*viaFixture) Principal // nil: the actor's own credential
	}
	tests := []struct {
		name string
		// do makes the add and returns the channel's name.
		do func(t *testing.T, f *viaFixture)
		// want is the notices by recipient name, each naming the channel.
		want      func(f *viaFixture) map[string][]standingNoticeOf
		wantAudit *audit
	}{
		{"operator adds themselves to a private channel with a manager", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.op, f.cove, f.op, nil))
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"carol": {{"opal", "cove", "opal", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.op }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.op }, nil}},
		{"operator adds themselves by name", func(t *testing.T, f *viaFixture) {
			_, _, err := f.s.AddChannelMemberByName(f.ctx, principalActor(f.op.ID), f.cove.ID, f.op.ID, "opal")
			mustDo(t, err)
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"carol": {{"opal", "cove", "opal", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.op }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.op }, nil}},
		{"operator adds someone else", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.op, f.cove, f.dave, nil))
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"carol": {{"opal", "cove", "dave", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.op }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.dave }, nil}},
		{"operator adds a guest", func(t *testing.T, f *viaFixture) {
			g, err := f.s.CreateGuest(f.ctx, "system", NewGuest{Origin: schema.GuestOriginAddress, Idle: time.Hour, Absolute: 2 * time.Hour})
			mustDo(t, err)
			mustDo(t, f.put(f.op, f.cove, g.Principal, nil))
		}, nil, nil}, // checked by name below: a guest's name is made for it
		{"operator adds themselves to a public channel", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.op, f.dock, f.op, nil))
		}, nil, nil},
		{"operator adds themselves to a private channel with no manager: the owners", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.op, f.bare(t), f.op, nil))
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"root": {{"opal", "bare", "opal", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.op }, func(*viaFixture) string { return "bare" }, func(f *viaFixture) Principal { return f.op }, nil}},
		{"operator makes the person added the only manager: the owners", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.op, f.bare(t), f.dave, yes))
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"root": {{"opal", "bare", "dave", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.op }, func(*viaFixture) string { return "bare" }, func(f *viaFixture) Principal { return f.dave }, nil}},
		// Owners' adds count: the rule is keyed on the standing, not the role.
		{"owner adds themselves to a private channel with a manager", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.owner, f.cove, f.owner, nil))
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"carol": {{"root", "cove", "root", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.owner }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.owner }, nil}},
		{"the only owner adds themselves where nobody manages: audited, nobody to tell", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.owner, f.bare(t), f.owner, nil))
		}, nil, &audit{func(f *viaFixture) Principal { return f.owner }, func(*viaFixture) string { return "bare" }, func(f *viaFixture) Principal { return f.owner }, nil}},
		{"owner adds in a channel they manage by its own rules", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.owner, f.keep, f.dave, nil))
		}, nil, nil},
		{"ordinary manager adds", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
		}, nil, nil},
		{"ordinary manager adds by name", func(t *testing.T, f *viaFixture) {
			_, _, err := f.s.AddChannelMemberByName(f.ctx, principalActor(f.carol.ID), f.cove.ID, f.carol.ID, "dave")
			mustDo(t, err)
		}, nil, nil},
		{"a manager appointed on standing adds: the other managers", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
			_, err := f.s.SetChannelMemberManages(f.ctx, principalActor(f.op.ID), f.cove.ID, f.dave.ID, true, f.op.ID)
			mustDo(t, err)
			mustDo(t, f.put(f.dave, f.cove, f.erin, nil))
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"carol": {{"dave", "cove", "erin", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.dave }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.erin }, nil}},
		{"AI-admin door adds by id", func(t *testing.T, f *viaFixture) {
			_, _, err := f.s.AddChannelMemberIfAbsent(WithAdminDispatch(f.ctx), principalActor(f.agent.ID), f.cove.ID, f.agent.ID, MemberTarget{ID: f.dave.ID}, nil, false)
			mustDo(t, err)
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"carol": {{"helper", "cove", "dave", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.agent }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.dave }, nil}},
		{"AI-admin door where nobody manages: the owners", func(t *testing.T, f *viaFixture) {
			_, err := f.s.PutChannelMember(WithAdminDispatch(f.ctx), principalActor(f.agent.ID), f.bare(t).ID, f.dave.ID, f.agent.ID, nil, nil)
			mustDo(t, err)
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"root": {{"helper", "bare", "dave", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.agent }, func(*viaFixture) string { return "bare" }, func(f *viaFixture) Principal { return f.dave }, nil}},
		{"act-as: an operator on a credential the owner issued names the owner", func(t *testing.T, f *viaFixture) {
			_, err := f.s.PutChannelMember(f.credentialCtx(f.owner, f.op), principalActor(f.op.ID), f.cove.ID, f.op.ID, f.op.ID, nil, nil)
			mustDo(t, err)
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"carol": {{"opal", "cove", "opal", "root"}}}
		}, &audit{func(f *viaFixture) Principal { return f.op }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.op },
			func(f *viaFixture) Principal { return f.owner }}},
		{"act-as: the operator's own credential names no issuer", func(t *testing.T, f *viaFixture) {
			_, err := f.s.PutChannelMember(f.credentialCtx(f.op, f.op), principalActor(f.op.ID), f.cove.ID, f.op.ID, f.op.ID, nil, nil)
			mustDo(t, err)
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"carol": {{"opal", "cove", "opal", ""}}}
		}, &audit{func(f *viaFixture) Principal { return f.op }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.op }, nil}},
		// carol is cove's only manager and the actor, so the owners are told.
		{"act-as: a manager on a credential an operator issued adds on standing", func(t *testing.T, f *viaFixture) {
			_, err := f.s.PutChannelMember(f.credentialCtx(f.op, f.carol), principalActor(f.carol.ID), f.cove.ID, f.dave.ID, f.carol.ID, nil, nil)
			mustDo(t, err)
		}, func(*viaFixture) map[string][]standingNoticeOf {
			return map[string][]standingNoticeOf{"root": {{"carol", "cove", "dave", "opal"}}}
		}, &audit{func(f *viaFixture) Principal { return f.carol }, func(*viaFixture) string { return "cove" }, func(f *viaFixture) Principal { return f.dave },
			func(f *viaFixture) Principal { return f.op }}},
		{"no principal", func(t *testing.T, f *viaFixture) {
			_, err := f.s.AddChannelMember(f.ctx, "system", f.cove.ID, f.dave.ID, 0)
			mustDo(t, err)
		}, nil, nil},
		{"an existing member is not added again", func(t *testing.T, f *viaFixture) {
			mustDo(t, f.put(f.carol, f.cove, f.dave, nil))
			_, _, err := f.s.AddChannelMemberIfAbsent(f.ctx, principalActor(f.op.ID), f.cove.ID, f.op.ID, MemberTarget{ID: f.dave.ID}, nil, false)
			mustDo(t, err)
			mustDo(t, f.put(f.op, f.cove, f.dave, nil))
		}, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			tt.do(t, f)
			got := f.standingNotices(t)
			if tt.name == "operator adds a guest" {
				carol := got["carol"]
				if len(got) != 1 || len(carol) != 1 || carol[0].by != "opal" || carol[0].channel != "cove" || carol[0].member == "" {
					t.Errorf("notices = %+v, want one to carol naming opal, cove and the guest", got)
				}
				if n := len(f.standingAudit(t)); n != 1 {
					t.Errorf("audit rows = %d, want 1", n)
				}
				return
			}
			want := map[string][]standingNoticeOf{}
			if tt.want != nil {
				want = tt.want(f)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("notices = %+v, want %+v", got, want)
			}
			var wantAudit []string
			if a := tt.wantAudit; a != nil {
				ch, err := f.s.ChannelByName(f.ctx, a.channel(f))
				mustDo(t, err)
				detail := fmt.Sprintf("principal=%d standing=operator_standing", a.member(f).ID)
				if a.issuer != nil {
					detail += fmt.Sprintf(" issuer=%d", a.issuer(f).ID)
				}
				wantAudit = []string{principalActor(a.actor(f).ID) + " " + channelSubject(ch.ID) + " " + detail}
			}
			if gotAudit := f.standingAudit(t); !reflect.DeepEqual(gotAudit, wantAudit) {
				t.Errorf("audit = %q, want %q", gotAudit, wantAudit)
			}
		})
	}
}

// TestStandingNoticeRecipients: a disabled manager, a banned manager and the
// person added are not told; with only those, the enabled owners are, a
// disabled owner not.
func TestStandingNoticeRecipients(t *testing.T) {
	f := newViaFixture(t)
	second := f.human("sol")
	_, err := f.s.SetRole(f.ctx, principalActor(f.owner.ID), f.owner.ID, second.ID, RoleOperator, nil)
	mustDo(t, err)
	_, err = f.s.db.Exec("UPDATE principals SET owner = 1 WHERE id = ?", second.ID)
	mustDo(t, err)
	gone := f.human("gone")
	_, err = f.s.db.Exec("UPDATE principals SET role = 'operator', owner = 1, disabled_at = 1 WHERE id = ?", gone.ID)
	mustDo(t, err)
	// erin manages cove too, then is disabled.
	yes := boolPtr(true)
	mustDo(t, f.put(f.carol, f.cove, f.erin, nil))
	_, err = f.s.SetChannelMemberManages(f.ctx, principalActor(f.owner.ID), f.cove.ID, f.erin.ID, true, f.owner.ID)
	mustDo(t, err)
	_, err = f.s.db.Exec("UPDATE principals SET disabled_at = 1 WHERE id = ?", f.erin.ID)
	mustDo(t, err)
	// carol, the other manager, is banned from cove.
	_, err = f.s.db.Exec("INSERT INTO channel_bans (channel_id, principal_id, created_by, created_at) VALUES (?, ?, ?, ?)",
		f.cove.ID, f.carol.ID, f.owner.ID, f.now.UnixMilli())
	mustDo(t, err)
	mustDo(t, f.put(f.op, f.cove, f.dave, yes))
	got := map[string]int{}
	for _, p := range []Principal{f.owner, second, gone, f.op, f.carol, f.dave, f.erin} {
		notices, err := f.s.ListAccountNotices(f.ctx, p.ID)
		mustDo(t, err)
		for _, n := range notices {
			if n.Kind == schema.AccountNoticeKindOperatorJoinedByStanding {
				got[p.Name]++
			}
		}
	}
	if want := map[string]int{"root": 1, "sol": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("notices by recipient = %v, want %v", got, want)
	}
}

// TestStandingNoticeAddUnchanged: announcing the add changes nothing about
// it: what it answers, the membership it writes (can_decide, manages, via,
// added_by) and its member_added row, against the same add in a public
// channel, which is not announced.
func TestStandingNoticeAddUnchanged(t *testing.T) {
	type outcome struct {
		added                  bool
		canDecide, manages     bool
		via                    string
		addedBy                int64
		memberAdded, manageRow int
	}
	read := func(t *testing.T, f *viaFixture, ch Channel, p Principal, added bool) outcome {
		t.Helper()
		o := outcome{added: added}
		mustDo(t, f.s.db.QueryRow("SELECT can_decide, manages, via, added_by FROM channel_members WHERE channel_id = ? AND principal_id = ?",
			ch.ID, p.ID).Scan(&o.canDecide, &o.manages, &o.via, &o.addedBy))
		mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE action = ? AND subject = ? AND detail LIKE ?",
			AuditMemberAdded, channelSubject(ch.ID), memberDetail(p.ID)+"%").Scan(&o.memberAdded))
		mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE action = ? AND subject = ? AND detail = ?",
			AuditMemberManageGranted, channelSubject(ch.ID), memberDetail(p.ID)).Scan(&o.manageRow))
		return o
	}
	no, yes := boolPtr(false), boolPtr(true)
	tests := []struct {
		name string
		add  func(f *viaFixture, ch Channel) (Principal, bool, error)
		want outcome
	}{
		{"PUT self-add", func(f *viaFixture, ch Channel) (Principal, bool, error) {
			added, err := f.s.PutChannelMember(f.ctx, principalActor(f.op.ID), ch.ID, f.op.ID, f.op.ID, nil)
			return f.op, added, err
		}, outcome{added: true, canDecide: true, via: "operator_standing", memberAdded: 1}},
		{"PUT someone else without the right to decide", func(f *viaFixture, ch Channel) (Principal, bool, error) {
			added, err := f.s.PutChannelMember(f.ctx, principalActor(f.op.ID), ch.ID, f.dave.ID, f.op.ID, no)
			return f.dave, added, err
		}, outcome{added: true, via: "operator_standing", memberAdded: 1}},
		{"PUT someone else as a manager", func(f *viaFixture, ch Channel) (Principal, bool, error) {
			added, err := f.s.PutChannelMember(f.ctx, principalActor(f.op.ID), ch.ID, f.dave.ID, f.op.ID, nil, yes)
			return f.dave, added, err
		}, outcome{added: true, canDecide: true, manages: true, via: "operator_standing", memberAdded: 1, manageRow: 1}},
		{"POST by name", func(f *viaFixture, ch Channel) (Principal, bool, error) {
			_, added, err := f.s.AddChannelMemberByName(f.ctx, principalActor(f.op.ID), ch.ID, f.op.ID, "dave")
			return f.dave, added, err
		}, outcome{added: true, via: "operator_standing", memberAdded: 1}},
		{"POST with the right to decide", func(f *viaFixture, ch Channel) (Principal, bool, error) {
			_, added, err := f.s.AddChannelMemberIfAbsent(f.ctx, principalActor(f.op.ID), ch.ID, f.op.ID, MemberTarget{ID: f.dave.ID}, yes, false)
			return f.dave, added, err
		}, outcome{added: true, canDecide: true, via: "operator_standing", memberAdded: 1}},
		{"the door", func(f *viaFixture, ch Channel) (Principal, bool, error) {
			_, added, err := f.s.AddChannelMemberIfAbsent(WithAdminDispatch(f.ctx), principalActor(f.agent.ID), ch.ID, f.agent.ID, MemberTarget{ID: f.dave.ID}, nil, false)
			return f.dave, added, err
		}, outcome{added: true, via: "operator_standing", memberAdded: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, private := range []bool{true, false} {
				f := newViaFixture(t)
				ch := f.dock
				if private {
					ch = f.cove
				}
				p, added, err := tt.add(f, ch)
				mustDo(t, err)
				got := read(t, f, ch, p, added)
				want := tt.want
				want.addedBy = f.op.ID
				if tt.name == "the door" {
					want.addedBy = f.agent.ID
				}
				if got != want {
					t.Errorf("private=%t: outcome = %+v, want %+v", private, got, want)
				}
				if n := len(f.standingAudit(t)); (n == 1) != private {
					t.Errorf("private=%t: %d standing audit rows", private, n)
				}
			}
		})
	}
}

// TestStandingNoticeRollback: the membership, its member_added row, the
// notice and the standing audit row are written together or not at all.
// A write that fails at the notice, or at the standing audit row, leaves
// none of them, and the add answers the error.
func TestStandingNoticeRollback(t *testing.T) {
	tests := []struct {
		name    string
		trigger string
	}{
		{"the notice fails", `CREATE TRIGGER fail_notice BEFORE INSERT ON account_notices
			WHEN NEW.kind = 'operator_joined_by_standing' BEGIN SELECT RAISE(ABORT, 'notice refused'); END`},
		{"the audit row fails", `CREATE TRIGGER fail_audit BEFORE INSERT ON audit_events
			WHEN NEW.action = 'channel_joined_by_operator_standing' BEGIN SELECT RAISE(ABORT, 'audit refused'); END`},
	}
	adds := []struct {
		name string
		add  func(f *viaFixture) error
	}{
		{"PUT", func(f *viaFixture) error { return f.put(f.op, f.cove, f.op, nil) }},
		{"POST", func(f *viaFixture) error {
			_, _, err := f.s.AddChannelMemberByName(f.ctx, principalActor(f.op.ID), f.cove.ID, f.op.ID, "opal")
			return err
		}},
		{"the manager branch", func(f *viaFixture) error {
			_, err := f.s.PutChannelMember(f.credentialCtx(f.op, f.carol), principalActor(f.carol.ID), f.cove.ID, f.dave.ID, f.carol.ID, nil)
			return err
		}},
		{"a guest", func(f *viaFixture) error {
			g, err := f.s.CreateGuest(f.ctx, "system", NewGuest{Origin: schema.GuestOriginAddress, Idle: time.Hour, Absolute: 2 * time.Hour})
			if err != nil {
				return err
			}
			return f.put(f.op, f.cove, g.Principal, nil)
		}},
	}
	count := func(t *testing.T, f *viaFixture, query string, args ...any) int {
		t.Helper()
		var n int
		mustDo(t, f.s.db.QueryRow(query, args...).Scan(&n))
		return n
	}
	for _, tt := range tests {
		for _, a := range adds {
			t.Run(tt.name+"/"+a.name, func(t *testing.T) {
				f := newViaFixture(t)
				members := count(t, f, "SELECT COUNT(*) FROM channel_members WHERE channel_id = ?", f.cove.ID)
				// The rows about cove: setting up an add (a credential, a
				// guest) writes audit rows of its own elsewhere.
				coveAudit := "SELECT COUNT(*) FROM audit_events WHERE subject = '" + channelSubject(f.cove.ID) + "'"
				audits := count(t, f, coveAudit)
				_, err := f.s.db.Exec(tt.trigger)
				mustDo(t, err)
				err = a.add(f)
				if err == nil || !strings.Contains(err.Error(), "refused") {
					t.Fatalf("add = %v, want the injected failure", err)
				}
				if n := count(t, f, "SELECT COUNT(*) FROM channel_members WHERE channel_id = ?", f.cove.ID); n != members {
					t.Errorf("members of cove = %d, want %d: the membership outlived its notice", n, members)
				}
				if n := count(t, f, coveAudit); n != audits {
					t.Errorf("audit rows = %d, want %d", n, audits)
				}
				if n := count(t, f, "SELECT COUNT(*) FROM account_notices"); n != 0 {
					t.Errorf("notices = %d, want 0", n)
				}
			})
		}
	}
}

// TestStandingNoticeKinds: the notice is built for reuse by kind of
// standing. operator_standing has its notice and action; break-glass has
// none until multi mode's P4 adds one, so a write on it fails closed rather
// than unannounced; an ordinary via writes nothing.
func TestStandingNoticeKinds(t *testing.T) {
	f := newViaFixture(t)
	tests := []struct {
		via     schema.ChannelMembershipVia
		wantErr bool
		notices int
	}{
		{schema.ChannelMembershipViaOperatorStanding, false, 1},
		{schema.ChannelMembershipViaBreakGlass, true, 0},
		{schema.ChannelMembershipViaAdded, false, 0},
		{schema.ChannelMembershipViaInvite, false, 0},
		{schema.ChannelMembershipViaSelfJoin, false, 0},
	}
	for _, tt := range tests {
		t.Run(string(tt.via), func(t *testing.T) {
			var notices int
			err := f.s.withImmediateTx(f.ctx, func(tx execer) error {
				if err := noticeMembershipByStandingTx(f.ctx, tx, principalActor(f.op.ID), tt.via, f.cove.ID, f.dave.ID, f.op.ID, f.now); err != nil {
					return err
				}
				if err := tx.QueryRowContext(f.ctx, "SELECT COUNT(*) FROM account_notices").Scan(&notices); err != nil {
					return err
				}
				return errors.New("roll back")
			})
			if gotErr := err != nil && err.Error() != "roll back"; gotErr != tt.wantErr {
				t.Errorf("err = %v, wantErr %t", err, tt.wantErr)
			}
			if !tt.wantErr && notices != tt.notices {
				t.Errorf("notices = %d, want %d", notices, tt.notices)
			}
		})
	}
	var kinds []string
	for via, n := range standingNotices {
		kinds = append(kinds, string(via)+"="+string(n.kind)+"/"+n.action)
	}
	sort.Strings(kinds)
	if want := []string{"operator_standing=operator_joined_by_standing/channel_joined_by_operator_standing"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("standingNotices = %v, want %v", kinds, want)
	}
}
