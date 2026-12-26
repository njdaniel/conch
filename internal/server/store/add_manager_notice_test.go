package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// Adding someone and making them a manager in one PUT (issue #3421, ADR-014
// B6-G): the same rows, in the same order, as an add and then a grant. The
// fixture is viaFixture's.

// auditFrom is every audit row after id, as "action actor subject detail".
func (f *viaFixture) auditFrom(t *testing.T, id int64) []string {
	t.Helper()
	return f.lines(t, "SELECT action || ' ' || actor || ' ' || subject || ' ' || detail FROM audit_events WHERE id > ? ORDER BY id", id)
}

// allNotices is every account notice in the order written, as
// "recipient kind by channel member issuer".
func (f *viaFixture) allNotices(t *testing.T) []string {
	t.Helper()
	return f.lines(t, `SELECT p.name || ' ' || n.kind || ' by=' || n.by_name || ' in=' || n.channel_name || ' of=' || n.member_name || ' issuer=' || n.issuer_name
		FROM account_notices n JOIN principals p ON p.id = n.principal_id ORDER BY n.id`)
}

func (f *viaFixture) lines(t *testing.T, query string, args ...any) []string {
	t.Helper()
	rows, err := f.s.db.Query(query, args...)
	mustDo(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var line string
		mustDo(t, rows.Scan(&line))
		out = append(out, line)
	}
	mustDo(t, rows.Err())
	return out
}

// TestAddManagerInOneRequest: PUT with manages on someone not in the channel
// against PUT without it and then PUT with it, over the actor, the channel
// and the credential. Both leave the same membership, audit rows and
// notices; a manager made on standing in a private channel is announced as
// one, and one made by the channel's own rules, by no principal or in a
// public channel is not.
func TestAddManagerInOneRequest(t *testing.T) {
	const (
		joined  = schema.AuditActionChannelJoinedByOperatorStanding
		granted = schema.AuditActionChannelManagesGrantedByOperatorStanding
	)
	plain := []string{AuditMemberAdded, AuditMemberManageGranted}
	announced := []string{AuditMemberAdded, joined, AuditMemberManageGranted, granted}
	opal := func(f *viaFixture) Principal { return f.op }
	root := func(f *viaFixture) Principal { return f.owner }
	dave := func(f *viaFixture) Principal { return f.dave }
	helper := func(f *viaFixture) Principal { return f.agent }
	nobody := func(*viaFixture) Principal { return Principal{} }
	cove := func(_ *testing.T, f *viaFixture) Channel { return f.cove }
	dock := func(_ *testing.T, f *viaFixture) Channel { return f.dock }
	door := func(f *viaFixture) context.Context { return WithAdminDispatch(f.ctx) }
	notices := func(to, by, ch, member, issuer string) []string {
		tail := fmt.Sprintf(" by=%s in=%s of=%s issuer=%s", by, ch, member, issuer)
		return []string{to + " operator_joined_by_standing" + tail, to + " operator_granted_manages_by_standing" + tail}
	}
	tests := []struct {
		name          string
		actor, target func(*viaFixture) Principal
		channel       func(t *testing.T, f *viaFixture) Channel
		ctx           func(*viaFixture) context.Context // nil: f.ctx
		actions       []string
		notices       []string
	}{
		{"an operator, private", opal, dave, cove, nil, announced, notices("carol", "opal", "cove", "dave", "")},
		{"an operator, public", opal, dave, dock, nil, plain, nil},
		{"an owner, private", root, dave, cove, nil, announced, notices("carol", "root", "cove", "dave", "")},
		{"an owner, public", root, dave, dock, nil, plain, nil},
		{"an AI administrator, private", helper, dave, cove, door, announced, notices("carol", "helper", "cove", "dave", "")},
		{"an AI administrator, public", helper, dave, dock, door, plain, nil},
		{"an operator, themselves, private", opal, opal, cove, nil, announced, notices("carol", "opal", "cove", "opal", "")},
		{"an operator, where nobody manages: the owners", opal, dave, func(t *testing.T, f *viaFixture) Channel { return f.bare(t) }, nil,
			announced, notices("root", "opal", "bare", "dave", "")},
		{"an operator on a credential the owner issued", opal, dave, cove, func(f *viaFixture) context.Context { return f.credentialCtx(f.owner, f.op) },
			announced, notices("carol", "opal", "cove", "dave", "root")},
		// The own join of a channel public only on standing is announced,
		// the grant there is not (issues #3220, #3208).
		{"an operator, themselves, public on standing", opal, opal, func(t *testing.T, f *viaFixture) Channel {
			mustDo(t, f.publicise(f.op, f.cove))
			return f.cove
		}, nil, []string{AuditMemberAdded, joined, AuditMemberManageGranted}, notices("carol", "opal", "cove", "opal", "")[:1]},
		// Not on standing: nothing is announced.
		{"the owner as the channel's own manager, private", root, dave, func(_ *testing.T, f *viaFixture) Channel { return f.keep }, nil, plain, nil},
		{"an operator as the channel's own manager, private", opal, dave, func(_ *testing.T, f *viaFixture) Channel {
			return f.create(f.op, "bay", schema.ChannelPrivate)
		}, nil, plain, nil},
		{"an operator as the channel's own manager, public", opal, dave, func(_ *testing.T, f *viaFixture) Channel {
			return f.create(f.op, "bay", schema.ChannelPublic)
		}, nil, plain, nil},
		{"no principal", nobody, dave, cove, nil, plain, nil},
	}
	type outcome struct {
		member, audit, notices []string
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := func(steps ...*bool) outcome {
				f := newViaFixture(t)
				ch := tt.channel(t, f)
				ctx := f.ctx
				if tt.ctx != nil {
					ctx = tt.ctx(f)
				}
				actor, target := tt.actor(f), tt.target(f)
				var last int64
				mustDo(t, f.s.db.QueryRow("SELECT MAX(id) FROM audit_events").Scan(&last))
				for _, manages := range steps {
					_, err := f.s.PutChannelMember(ctx, principalActor(actor.ID), ch.ID, target.ID, actor.ID, nil, manages)
					mustDo(t, err)
				}
				return outcome{
					member: f.lines(t, `SELECT 'by=' || COALESCE(added_by, 0) || ' can_decide=' || can_decide || ' manages=' || manages || ' ordinary=' || manages_ordinary || ' via=' || via
						FROM channel_members WHERE channel_id = ? AND principal_id = ?`, ch.ID, target.ID),
					audit:   f.auditFrom(t, last),
					notices: f.allNotices(t),
				}
			}
			one := run(boolPtr(true))
			two := run(nil, boolPtr(true))
			if !reflect.DeepEqual(one, two) {
				t.Errorf("one request and two differ:\none %q\ntwo %q", one, two)
			}
			var actions []string
			for _, row := range one.audit {
				actions = append(actions, strings.Fields(row)[0])
			}
			if !slices.Equal(actions, tt.actions) {
				t.Errorf("audit actions = %q, want %q", actions, tt.actions)
			}
			if !slices.Equal(one.notices, tt.notices) {
				t.Errorf("notices = %q, want %q", one.notices, tt.notices)
			}
		})
	}
}

// TestAddManagerByManagerRefused: a channel manager without manage_channels
// still may not make a manager with an add, and the refusal writes nothing.
func TestAddManagerByManagerRefused(t *testing.T) {
	f := newViaFixture(t)
	var last int64
	mustDo(t, f.s.db.QueryRow("SELECT MAX(id) FROM audit_events").Scan(&last))
	if err := f.put(f.carol, f.cove, f.dave, boolPtr(true)); !errors.Is(err, ErrManagerRefused) {
		t.Fatalf("err = %v, want ErrManagerRefused", err)
	}
	if rows, notices := f.auditFrom(t, last), f.allNotices(t); len(rows) != 0 || len(notices) != 0 || f.isMember(t, f.cove, f.dave) {
		t.Errorf("the refusal wrote audit %q, notices %q, member %t", rows, notices, f.isMember(t, f.cove, f.dave))
	}
}

// TestAddManagerInOneRequestRollback: the add, the grant and what announces
// them are one write: when the grant's notice or its audit row fails, the
// person is not added either.
func TestAddManagerInOneRequestRollback(t *testing.T) {
	for _, tt := range []struct{ name, trigger string }{
		{"the notice fails", `CREATE TRIGGER fail_notice BEFORE INSERT ON account_notices
			WHEN NEW.kind = 'operator_granted_manages_by_standing' BEGIN SELECT RAISE(ABORT, 'notice refused'); END`},
		{"the audit row fails", `CREATE TRIGGER fail_audit BEFORE INSERT ON audit_events
			WHEN NEW.action = 'channel_manages_granted_by_operator_standing' BEGIN SELECT RAISE(ABORT, 'audit refused'); END`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newViaFixture(t)
			var last int64
			mustDo(t, f.s.db.QueryRow("SELECT MAX(id) FROM audit_events").Scan(&last))
			_, err := f.s.db.Exec(tt.trigger)
			mustDo(t, err)
			if err := f.put(f.op, f.cove, f.dave, boolPtr(true)); err == nil || !strings.Contains(err.Error(), "refused") {
				t.Fatalf("put = %v, want the injected failure", err)
			}
			if rows, notices := f.auditFrom(t, last), f.allNotices(t); len(rows) != 0 || len(notices) != 0 || f.isMember(t, f.cove, f.dave) {
				t.Errorf("after the failure: audit %q, notices %q, member %t; want nothing", rows, notices, f.isMember(t, f.cove, f.dave))
			}
		})
	}
}
