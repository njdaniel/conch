package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// permissionAuditFixture is a store with an owner, a non-owner operator, a
// human member and an agent (role member), and an invite made by each of the
// first three, written straight into the table: these tests are about which
// rows are read, not how invites are made.
type permissionAuditFixture struct {
	s                       *Store
	owner, op, member, bot  Principal
	ownerInv, opInv, memInv int64
}

func newPermissionAuditFixture(t *testing.T) *permissionAuditFixture {
	t.Helper()
	ctx := context.Background()
	f := &permissionAuditFixture{s: openTestStore(t)}
	var err error
	if f.owner, _, _, err = f.s.BootstrapOperator(ctx, "owner"); err != nil {
		t.Fatal(err)
	}
	mk := func(kind PrincipalKind, name string) Principal {
		t.Helper()
		p, err := f.s.CreatePrincipal(ctx, kind, name)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	f.op, f.member, f.bot = mk(PrincipalHuman, "op"), mk(PrincipalHuman, "member"), mk(PrincipalAgent, "bot")
	no := false
	if _, err := f.s.SetRole(ctx, principalActor(f.owner.ID), f.owner.ID, f.op.ID, RoleOperator, &no); err != nil {
		t.Fatal(err)
	}
	// Made after the operator's promotion, which the maker's role at the
	// time is read from (memberMadeInviteSQL).
	time.Sleep(2 * time.Millisecond)
	for i, maker := range []int64{f.owner.ID, f.op.ID, f.member.ID} {
		id := int64(100 + i)
		if _, err := f.s.db.ExecContext(ctx,
			`INSERT INTO invites (id, kind, code_hash, created_by, created_at, expires_at, credential_lifetime_ms, link)
			 VALUES (?, 'open', ?, ?, ?, 0, 1, 'member')`, id, fmt.Sprintf("hash-%d", id), maker, time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	f.ownerInv, f.opInv, f.memInv = 100, 101, 102
	return f
}

func (f *permissionAuditFixture) row(t *testing.T, actor, action, subject string, at time.Time) int64 {
	t.Helper()
	e, err := f.s.AppendAuditEventAt(context.Background(), actor, action, subject, "", at)
	if err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func auditIDs(events []AuditEvent) []int64 {
	out := make([]int64, len(events))
	for i, e := range events {
		out[i] = e.ID
	}
	return out
}

func TestListPermissionAuditEvents(t *testing.T) {
	ctx := context.Background()
	f := newPermissionAuditFixture(t)
	at := time.Now()
	owner, op, member := principalActor(f.owner.ID), principalActor(f.op.ID), principalActor(f.member.ID)
	perm := f.row(t, owner, AuditPermissionsChanged, "server", at)
	memMade := f.row(t, member, AuditInviteCreated, inviteSubject(f.memInv), at)
	f.row(t, op, AuditInviteCreated, inviteSubject(f.opInv), at)
	// Closed by an operator, but the link is a member's.
	memClosed := f.row(t, op, AuditInviteClosed, inviteSubject(f.memInv), at)
	f.row(t, owner, AuditInviteCreated, inviteSubject(f.ownerInv), at)
	f.row(t, member, "message.post", "message:1", at)
	// Subjects that only look like the member's invite.
	f.row(t, member, AuditInviteCreated, fmt.Sprintf("invite:0%d", f.memInv), at)
	f.row(t, member, AuditInviteCreated, fmt.Sprintf("invite:%dx", f.memInv), at)
	f.row(t, member, AuditInviteCreated, "invite:999", at)
	// A member-made action outside the member-made list is not read as one.
	f.row(t, member, AuditInviteRedeemed, inviteSubject(f.memInv), at)
	perm2 := f.row(t, "system", AuditPermissionsChanged, "server", at)

	links := []string{AuditInviteCreated, AuditInviteClosed}
	tests := []struct {
		name string
		q    PermissionAuditQuery
		want []int64
	}{
		{"actions, newest first", PermissionAuditQuery{Actions: []string{AuditPermissionsChanged}, Limit: 10}, []int64{perm2, perm}},
		{"member-made links only", PermissionAuditQuery{MemberLinkActions: links, Limit: 10}, []int64{memClosed, memMade}},
		{"both", PermissionAuditQuery{Actions: []string{AuditPermissionsChanged}, MemberLinkActions: links, Limit: 10}, []int64{perm2, memClosed, memMade, perm}},
		{"a limit", PermissionAuditQuery{Actions: []string{AuditPermissionsChanged}, MemberLinkActions: links, Limit: 2}, []int64{perm2, memClosed}},
		{"below a cursor", PermissionAuditQuery{Actions: []string{AuditPermissionsChanged}, MemberLinkActions: links, Before: memClosed, Limit: 10}, []int64{memMade, perm}},
		{"below the first row", PermissionAuditQuery{Actions: []string{AuditPermissionsChanged}, Before: perm, Limit: 10}, []int64{}},
		{"nothing selected", PermissionAuditQuery{Limit: 10}, []int64{}},
		{"an action nobody wrote", PermissionAuditQuery{Actions: []string{"nope"}, Limit: 10}, []int64{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := f.s.ListPermissionAuditEvents(ctx, tt.q)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil {
				t.Fatal("rows = nil, want a slice")
			}
			if ids := auditIDs(got); !slices.Equal(ids, tt.want) {
				t.Errorf("ids = %v, want %v", ids, tt.want)
			}
		})
	}

	// A member promoted to operator after making a link still made it as a
	// member; an operator demoted to member is a member now, their earlier
	// links included. The owner's link is never a member's.
	time.Sleep(2 * time.Millisecond)
	no := false
	if _, err := f.s.SetRole(ctx, owner, f.owner.ID, f.member.ID, RoleOperator, &no); err != nil {
		t.Fatal(err)
	}
	created := func() []string {
		t.Helper()
		got, err := f.s.ListPermissionAuditEvents(ctx, PermissionAuditQuery{MemberLinkActions: []string{AuditInviteCreated}, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var subjects []string
		for _, e := range got {
			subjects = append(subjects, e.Subject)
		}
		return subjects
	}
	if got := created(); !slices.Equal(got, []string{inviteSubject(f.memInv)}) {
		t.Errorf("after the member's promotion: %v, want the member's link alone", got)
	}
	if _, err := f.s.SetRole(ctx, owner, f.owner.ID, f.op.ID, RoleMember, nil); err != nil {
		t.Fatal(err)
	}
	if got := created(); !slices.Equal(got, []string{inviteSubject(f.opInv), inviteSubject(f.memInv)}) {
		t.Errorf("after the operator's demotion: %v, want the demoted operator's link and the member's", got)
	}

	for _, q := range []PermissionAuditQuery{{Limit: 0}, {Limit: -1}, {Limit: 1, Before: -1}} {
		if _, err := f.s.ListPermissionAuditEvents(ctx, q); err == nil {
			t.Errorf("query %+v: no error", q)
		}
	}
}

// The count is of channel_created rows by members in (since, until]: the
// row exactly seven days old is out, one a millisecond younger is in.
func TestCountMemberChannelsCreated(t *testing.T) {
	ctx := context.Background()
	f := newPermissionAuditFixture(t)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	since := now.Add(-7 * 24 * time.Hour)
	member, bot := principalActor(f.member.ID), principalActor(f.bot.ID)
	for _, r := range []struct {
		actor, action string
		at            time.Time
	}{
		{member, AuditChannelCreated, since},                                  // the boundary: out
		{member, AuditChannelCreated, since.Add(-time.Hour)},                  // older: out
		{member, AuditChannelCreated, since.Add(time.Millisecond)},            // in
		{member, AuditChannelCreated, now},                                    // in
		{member, AuditChannelCreated, now.Add(time.Millisecond)},              // after now: out
		{bot, AuditChannelCreated, now.Add(-time.Hour)},                       // an agent is a member: in
		{principalActor(f.op.ID), AuditChannelCreated, now.Add(-time.Hour)},   // operator: out
		{principalActor(f.owner.ID), AuditChannelCreated, now},                // owner: out
		{"system", AuditChannelCreated, now},                                  // no principal: out
		{fmt.Sprintf("principal:0%d", f.member.ID), AuditChannelCreated, now}, // not the canonical form: out
		{member, AuditChannelCreateRefused, now},                              // another action: out
	} {
		f.row(t, r.actor, r.action, "channel:1", r.at)
	}
	got, err := f.s.CountMemberChannelsCreated(ctx, since, now)
	if err != nil {
		t.Fatal(err)
	}
	if got != 3 {
		t.Errorf("count = %d, want 3", got)
	}
	// A millisecond later the row at since+1ms is on the boundary, and out.
	if got, err := f.s.CountMemberChannelsCreated(ctx, since.Add(time.Millisecond), now.Add(time.Millisecond)); err != nil || got != 3 {
		t.Errorf("a millisecond later: count = %d, %v; want 3 (one out at the start, one in at the end)", got, err)
	}
}
