package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// Who adds the voice grants (issues #3241 and #3247; 03-design.md §5.2, §5.3
// item 5): an owner, by their own act, or the host directly; the sponsor within
// the ceiling, held for approval; nobody else. A held request whose voice is
// above the ceiling is voided at apply, writing nothing. A grant already stored
// is not asked again, and anybody who may narrow the manifest removes it. The
// ceiling's own table is TestVoiceCeilingTable.

func voiceReq(channelID int64, perms ...schema.ChannelPermission) schema.PutAgentManifestRequestV1 {
	req := grantReq(schema.ChannelGrant{ChannelID: channelID, Permissions: append([]schema.ChannelPermission{schema.ChannelPermissionRead}, perms...)})
	return req
}

// voiceWriters are the writers of a manifest and what each is answered when
// they add a voice grant: nil is stored. ctx is the request's; actor its audit
// actor.
var voiceWriters = []struct {
	name  string
	actor func(t *testing.T, f *scopeFixture) (context.Context, string)
	want  error
	// raises: the held write's request can be raised.
	raises bool
}{
	{name: "an owner", actor: func(_ *testing.T, f *scopeFixture) (context.Context, string) {
		return context.Background(), f.ownerA
	}},
	{name: "an owner on a credential another owner made", actor: func(t *testing.T, f *scopeFixture) (context.Context, string) {
		return WithActingCredential(context.Background(), f.credOf(t, f.owner.ID, f.owner2.ID)), f.ownerA
	}},
	{name: "the host", actor: func(*testing.T, *scopeFixture) (context.Context, string) {
		return context.Background(), "system"
	}},
	{name: "the sponsor, an operator", want: ErrAgentScopeRequestNeeded, raises: true, actor: func(_ *testing.T, f *scopeFixture) (context.Context, string) {
		return context.Background(), principalActor(f.op.ID)
	}},
	{name: "a manage_members holder who is not the sponsor", want: ErrManifestWidenNotPermitted, actor: func(_ *testing.T, f *scopeFixture) (context.Context, string) {
		return context.Background(), principalActor(f.op2.ID)
	}},
	// Not their own act, so not direct (the security review of issue #3241).
	{name: "an owner on a credential an operator made", want: ErrAgentScopeRequestNeeded, raises: true, actor: func(t *testing.T, f *scopeFixture) (context.Context, string) {
		return WithActingCredential(context.Background(), f.credOf(t, f.owner.ID, f.op.ID)), f.ownerA
	}},
	{name: "an owner on a credential that is not theirs", want: ErrAgentScopeRequestNeeded, actor: func(t *testing.T, f *scopeFixture) (context.Context, string) {
		return WithActingCredential(context.Background(), f.credOf(t, f.op2.ID, 0)), f.ownerA
	}},
	// The route let them through as an owner; the write reads the mark again.
	{name: "an owner who has just lost the mark", want: ErrManifestWidenNotPermitted, actor: func(t *testing.T, f *scopeFixture) (context.Context, string) {
		no := false
		_, err := f.s.SetRole(context.Background(), f.ownerA, f.owner.ID, f.owner2.ID, RoleOperator, &no)
		mustDo(t, err)
		return context.Background(), principalActor(f.owner2.ID)
	}},
	{name: "the agent itself", want: ErrManifestActorNotHuman, actor: func(_ *testing.T, f *scopeFixture) (context.Context, string) {
		return context.Background(), principalActor(f.agent.ID)
	}},
	{name: "another agent, of the same sponsor", want: ErrManifestActorNotHuman, actor: func(t *testing.T, f *scopeFixture) (context.Context, string) {
		return context.Background(), principalActor(f.agentOf(t, "other", f.op.ID).ID)
	}},
	{name: "an AI administrator", want: ErrManifestActorNotHuman, actor: func(t *testing.T, f *scopeFixture) (context.Context, string) {
		f.put(t, f.ownerA, schema.PermManageMembers)
		return WithAdminDispatch(context.Background()), principalActor(f.aiAdminFixture.agent.ID)
	}},
}

// withVoiceJoin adds the capability to req.
func withVoiceJoin(req schema.PutAgentManifestRequestV1) schema.PutAgentManifestRequestV1 {
	req.Capabilities = append(req.Capabilities, schema.CapabilityVoiceJoin)
	return req
}

// ownerSponsors moves the agent to an owner, who has no ceiling.
func (f *scopeFixture) ownerSponsors(t *testing.T) {
	t.Helper()
	_, err := f.s.SetAgentSponsor(context.Background(), f.ownerA, f.owner.ID, f.agent.ID, f.owner.ID)
	mustDo(t, err)
}

// noScopeRequest fails when any approval or scope request exists.
func (f *scopeFixture) noScopeRequest(t *testing.T) {
	t.Helper()
	for _, table := range []string{"approvals", "agent_scope_requests"} {
		var n int
		mustDo(t, f.s.db.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&n))
		if n != 0 {
			t.Errorf("%d rows in %s, want none", n, table)
		}
	}
}

// TestWhoAddsAVoiceGrant: an owner's own act and the host's add a voice grant
// directly. The sponsor's write, and an owner's on a credential an operator
// made, is held, whatever else it adds or removes, and its request can be
// raised. Everyone else is refused, an agent for another agent included, and
// no request is raised for them. Nothing is written by a held or refused one.
func TestWhoAddsAVoiceGrant(t *testing.T) {
	listen, talk := schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk
	for _, change := range []struct {
		name string
		// was is the manifest the host stored before, nil for none; req the
		// write under test.
		was func(f *scopeFixture) *schema.PutAgentManifestRequestV1
		req func(f *scopeFixture) schema.PutAgentManifestRequestV1
	}{
		{name: "first manifest, listen",
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.c.ID, listen) }},
		{name: "add talk beside a stored listen",
			was: func(f *scopeFixture) *schema.PutAgentManifestRequestV1 { r := voiceReq(f.c.ID, listen); return &r },
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.c.ID, talk, listen) }},
		{name: "add voice.join",
			was: func(f *scopeFixture) *schema.PutAgentManifestRequestV1 { r := voiceReq(f.c.ID, listen); return &r },
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(voiceReq(f.c.ID, listen)) }},
		{name: "swap listen for talk in one write",
			was: func(f *scopeFixture) *schema.PutAgentManifestRequestV1 { r := voiceReq(f.c.ID, listen); return &r },
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.c.ID, talk) }},
		{name: "move listen to another channel in one write",
			was: func(f *scopeFixture) *schema.PutAgentManifestRequestV1 { r := voiceReq(f.c.ID, listen); return &r },
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.d.ID, listen) }},
		{name: "add listen among grants a sponsor may ask for",
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
				r := grantReq(rw(f.c.ID), schema.ChannelGrant{ChannelID: f.d.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionPost, listen}})
				r.Capabilities = append(r.Capabilities, schema.CapabilityRunsManage)
				return r
			}},
	} {
		for _, w := range voiceWriters {
			t.Run(change.name+"/"+w.name, func(t *testing.T) {
				f := newScopeFixture(t)
				if change.was != nil {
					f.hostWrites(t, *change.was(f))
				}
				ctx, actor := w.actor(t, f)
				before, had := f.manifestOf(t)
				req := change.req(f)
				_, _, err := f.s.PutAgentManifest(ctx, actor, f.agent.ID, req)
				after, has := f.manifestOf(t)
				if w.want == nil {
					if err != nil || !has || len(addedVoiceGrants(&after, req)) != 0 {
						t.Fatalf("write = %v, manifest %+v; want it stored", err, after)
					}
					f.noScopeRequest(t)
					return
				}
				if !errors.Is(err, w.want) {
					t.Fatalf("write = %v, want %v", err, w.want)
				}
				if has != had || after.UpdatedAt != before.UpdatedAt {
					t.Errorf("a write that was not stored changed the manifest: %+v -> %+v", before, after)
				}
				id, _ := principalOfActor(actor)
				_, err = f.s.CreateApproval(ctx, f.scopeParams(id, req))
				if w.raises {
					mustDo(t, err)
					return
				}
				if err == nil {
					t.Error("a scope request was raised")
				}
				f.noScopeRequest(t)
			})
		}
	}
}

// TestVoiceGrantsWithRequestsOff: with no agent-scope channel named, the
// sponsor's write is refused as any other widening is, and an owner's applies.
func TestVoiceGrantsWithRequestsOff(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	f.nameScope(t, 0)
	req := voiceReq(f.c.ID, schema.ChannelPermissionVoiceTalk)
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), f.agent.ID, req); !errors.Is(err, ErrAgentScopeRequestsOff) {
		t.Fatalf("the sponsor's write = %v, want ErrAgentScopeRequestsOff", err)
	}
	if _, has := f.manifestOf(t); has {
		t.Fatal("a refused write was stored")
	}
	_, _, err := f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, req)
	mustDo(t, err)
}

// TestVoiceGrantsRemovedAtOnce: an owner, the sponsor, any other
// manage_members holder and the host each remove each voice grant, at once,
// with no approval, and a removal ends no credential.
func TestVoiceGrantsRemovedAtOnce(t *testing.T) {
	ctx := context.Background()
	listen, talk := schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk
	for _, removal := range []struct {
		name string
		req  func(f *scopeFixture) schema.PutAgentManifestRequestV1
	}{
		{"listen", func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(voiceReq(f.c.ID, talk)) }},
		{"talk", func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(voiceReq(f.c.ID, listen)) }},
		{"voice.join", func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.c.ID, listen, talk) }},
		{"all of it", func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.c.ID) }},
	} {
		for _, w := range []struct {
			name  string
			actor func(f *scopeFixture) string
		}{
			{"an owner", func(f *scopeFixture) string { return f.ownerA }},
			{"the sponsor", func(f *scopeFixture) string { return principalActor(f.op.ID) }},
			{"a manage_members holder", func(f *scopeFixture) string { return principalActor(f.op2.ID) }},
			{"the host", func(*scopeFixture) string { return "system" }},
		} {
			t.Run(removal.name+"/"+w.name, func(t *testing.T) {
				f := newScopeFixture(t)
				f.hostWrites(t, withVoiceJoin(voiceReq(f.c.ID, listen, talk)))
				cred := f.issue(t, f.op2.ID, 0, f.agent.ID)
				req := removal.req(f)
				_, _, revoked, err := f.s.PutAgentManifestRevoking(ctx, w.actor(f), f.agent.ID, req)
				if err != nil || len(revoked) != 0 {
					t.Fatalf("removal = %v, revoked %v; want applied, nothing revoked", err, revoked)
				}
				m, _ := f.manifestOf(t)
				if got, want := m.Allows(schema.CapabilityVoiceJoin), slices.Contains(req.Capabilities, schema.CapabilityVoiceJoin); got != want {
					t.Errorf("voice.join = %v, want %v", got, want)
				}
				for _, p := range []schema.ChannelPermission{listen, talk} {
					if got, want := m.AllowsChannel(f.c.ID, p), slices.Contains(req.Channels[0].Permissions, p); got != want {
						t.Errorf("%s = %v, want %v", p, got, want)
					}
				}
				if !f.live(t, "credentials", cred) {
					t.Error("a removal revoked a credential")
				}
				f.noScopeRequest(t)
			})
		}
	}
}

func (f *scopeFixture) live(t *testing.T, table string, id int64) bool {
	t.Helper()
	var live bool
	mustDo(t, f.s.db.QueryRow("SELECT revoked_at IS NULL FROM "+table+" WHERE id = ?", id).Scan(&live))
	return live
}

// TestVoiceGrantRevokesForeignAccess: a write that adds a voice grant ends,
// in its transaction, the agent's credentials and hooks behind which anybody
// stands who could not hold the voice the manifest grants (issue #3241): one
// who is neither the agent, the host nor an owner, and lacks use_voice or is
// not in every channel it grants voice in. xena is an operator in c only.
func TestVoiceGrantRevokesForeignAccess(t *testing.T) {
	ctx := context.Background()
	listen, talk := schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk
	inC := func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(voiceReq(f.c.ID, listen)) }
	byXena := func(_ *testing.T, _ *scopeFixture, xena int64) (int64, int64) { return xena, 0 }
	for _, tt := range []struct {
		name string
		// was is stored before the access is made; nil: no manifest.
		was func(f *scopeFixture) schema.PutAgentManifestRequestV1
		// by says who makes the agent's credential and hook, acting with
		// which credential (0: their own).
		by func(t *testing.T, f *scopeFixture, xena int64) (issuer, acting int64)
		// after runs once both exist, before the write.
		after func(t *testing.T, f *scopeFixture, xena, cred, hook int64)
		req   func(f *scopeFixture) schema.PutAgentManifestRequestV1
		// promote makes the issuer an owner before the write.
		promote bool
		host    bool
		live    bool
	}{
		{name: "made by an owner", live: true, by: func(_ *testing.T, f *scopeFixture, _ int64) (int64, int64) { return f.owner2.ID, 0 }},
		{name: "made on the host", live: true, by: byXena, after: func(t *testing.T, f *scopeFixture, _, cred, hook int64) {
			f.mustExec(t, "UPDATE credentials SET issued_by = NULL WHERE id = ?", cred)
			f.mustExec(t, "UPDATE hooks SET issued_by = NULL WHERE id = ?", hook)
		}},
		{name: "made by the agent itself", live: true, by: byXena, after: func(t *testing.T, f *scopeFixture, _, cred, hook int64) {
			f.mustExec(t, "UPDATE credentials SET issued_by = principal_id, self_made = 1 WHERE id = ?", cred)
			f.mustExec(t, "UPDATE hooks SET issued_by = principal_id WHERE id = ?", hook)
		}},
		{name: "made by somebody who could hold it", live: true, by: byXena},
		{name: "voice.join alone asks only use_voice", live: true,
			by: func(t *testing.T, f *scopeFixture, _ int64) (int64, int64) {
				f.ownerSponsors(t) // a sponsor with a ceiling adds it only beside a voice grant
				return f.op2.ID, 0
			},
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(grantReq(rw(f.c.ID))) }},
		{name: "made by somebody outside the channel",
			by: func(_ *testing.T, f *scopeFixture, _ int64) (int64, int64) { return f.op2.ID, 0 }},
		{name: "the host's write ends the same", host: true,
			by: func(_ *testing.T, f *scopeFixture, _ int64) (int64, int64) { return f.op2.ID, 0 }},
		{name: "made by somebody who has left the channel", by: byXena, after: func(t *testing.T, f *scopeFixture, xena, _, _ int64) {
			_, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, xena)
			mustDo(t, err)
		}},
		{name: "made by somebody whose voice is switched off", by: byXena, after: func(t *testing.T, f *scopeFixture, xena, _, _ int64) {
			_, err := f.s.SetVoiceAllowed(ctx, "system", 0, xena, false)
			mustDo(t, err)
		}},
		{name: "made by somebody whose role has no use_voice", by: func(t *testing.T, f *scopeFixture, xena int64) (int64, int64) {
			f.ownerSponsors(t) // or the operator who sponsors could not give voice either
			return byXena(t, f, xena)
		}, after: func(t *testing.T, f *scopeFixture, _, _, _ int64) {
			f.mustExec(t, `INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES ('operator', ?, 0, 0)
				ON CONFLICT (role, permission) DO UPDATE SET granted = 0`, string(schema.PermUseVoice))
		}},
		{name: "made by somebody now disabled", by: byXena, after: func(t *testing.T, f *scopeFixture, xena, _, _ int64) {
			_, err := f.s.DisablePrincipal(ctx, "system", xena)
			mustDo(t, err)
		}},
		{name: "made by an owner now disabled", by: func(_ *testing.T, f *scopeFixture, _ int64) (int64, int64) { return f.owner2.ID, 0 },
			after: func(t *testing.T, f *scopeFixture, _, _, _ int64) {
				_, err := f.s.DisablePrincipal(ctx, "system", f.owner2.ID)
				mustDo(t, err)
			}},
		{name: "made by another agent", by: byXena, after: func(t *testing.T, f *scopeFixture, _, cred, hook int64) {
			f.mustExec(t, "UPDATE credentials SET issued_by = ? WHERE id = ?", f.aiAdminFixture.agent.ID, cred)
			f.mustExec(t, "UPDATE hooks SET issued_by = ? WHERE id = ?", f.aiAdminFixture.agent.ID, hook)
		}},
		{name: "made by an owner now, on a credential somebody outside made", promote: true,
			by: func(t *testing.T, f *scopeFixture, _ int64) (int64, int64) {
				yuri := f.operator(t, "yuri").ID
				return yuri, f.issue(t, f.op2.ID, 0, yuri)
			}},
		{name: "made by an owner now, on a credential somebody who could hold it made", promote: true, live: true,
			by: func(t *testing.T, f *scopeFixture, xena int64) (int64, int64) {
				yuri := f.operator(t, "yuri").ID
				return yuri, f.issue(t, xena, 0, yuri)
			}},
		{name: "makers who cannot be told", by: byXena, after: func(t *testing.T, f *scopeFixture, _, cred, hook int64) {
			f.mustExec(t, "UPDATE credentials SET made_with = 999999 WHERE id = ?", cred)
			f.mustExec(t, "UPDATE hooks SET made_with = 999999 WHERE id = ?", hook)
		}},
		{name: "a grant in a second channel the maker is not in", by: byXena,
			was: inC, req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
				r := inC(f)
				r.Channels = append(r.Channels, schema.ChannelGrant{ChannelID: f.d.ID, Permissions: []schema.ChannelPermission{listen}})
				return r
			}},
		{name: "a stored grant from before the rule is judged with the added one",
			was: inC, by: func(_ *testing.T, f *scopeFixture, _ int64) (int64, int64) { return f.op2.ID, 0 },
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
				return withVoiceJoin(voiceReq(f.c.ID, listen, talk))
			}},
		{name: "a swap in one write adds",
			was: inC, by: func(_ *testing.T, f *scopeFixture, _ int64) (int64, int64) { return f.op2.ID, 0 },
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(voiceReq(f.c.ID, talk)) }},
		{name: "a write that adds no voice ends nothing", live: true,
			was: inC, by: func(_ *testing.T, f *scopeFixture, _ int64) (int64, int64) { return f.op2.ID, 0 },
			req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
				r := inC(f)
				r.Channels = append(r.Channels, rw(f.d.ID))
				return r
			}},
		{name: "a stored manifest that does not decode held nothing",
			was: inC, by: func(_ *testing.T, f *scopeFixture, _ int64) (int64, int64) { return f.op2.ID, 0 },
			after: func(t *testing.T, f *scopeFixture, _, _, _ int64) {
				f.mustExec(t, `UPDATE agent_manifests SET capabilities = '["voice.fly"]' WHERE principal_id = ?`, f.agent.ID)
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			xena := f.operator(t, "xena")
			for _, id := range []int64{xena.ID, f.agent.ID} {
				_, err := f.s.AddChannelMember(ctx, "system", f.c.ID, id, 0)
				mustDo(t, err)
			}
			if tt.was != nil {
				f.hostWrites(t, tt.was(f))
			}
			issuer, with := tt.by(t, f, xena.ID)
			cred := f.issue(t, issuer, with, f.agent.ID)
			h, err := f.s.CreateHook(f.acting(t, issuer, with), principalActor(issuer), "tok-agent", f.c.ID, f.agent.ID)
			mustDo(t, err)
			if tt.after != nil {
				tt.after(t, f, xena.ID, cred, h.ID)
			}
			if tt.promote {
				yes := true
				_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, issuer, RoleOperator, &yes)
				mustDo(t, err)
			}
			req, actor := inC(f), f.ownerA
			if tt.req != nil {
				req = tt.req(f)
			}
			if tt.host {
				actor = "system"
			}
			_, _, revoked, err := f.s.PutAgentManifestRevoking(ctx, actor, f.agent.ID, req)
			if err != nil {
				t.Fatalf("write: %v", err)
			}
			for table, id := range map[string]int64{"credentials": cred, "hooks": h.ID} {
				if live := f.live(t, table, id); live != tt.live {
					t.Errorf("%s row live = %v after the write, want %v", table, live, tt.live)
				}
			}
			// The caller closes the sockets of what it is told of.
			if got := slices.Contains(revoked, cred); got == tt.live {
				t.Errorf("revoked = %v, credential %d; want it listed: %v", revoked, cred, !tt.live)
			}
			var details []string
			for _, action := range []string{"credential_revoked", "hook_revoked", AuditAgentAccessRevoked} {
				for _, e := range auditRowsOf(t, f.s, action) {
					if e.Actor == actor && e.Subject == principalActor(f.agent.ID) {
						details = append(details, action+" "+e.Detail)
					}
				}
			}
			if tt.live {
				if len(details) != 0 {
					t.Errorf("audit rows %q, want none", details)
				}
				return
			}
			if len(details) != 3 || !strings.HasSuffix(details[0], "reason=agent voice widened") ||
				!strings.HasSuffix(details[1], "reason=agent voice widened") ||
				details[2] != AuditAgentAccessRevoked+" credentials=1 hooks=1 reason=voice widened" {
				t.Errorf("audit rows %q, want one per revocation and the count", details)
			}
		})
	}
}

// TestVoiceGrantKeepsThePermissionsRule: a write that widens Permissions and
// adds voice ends everything a non-owner made, as widening Permissions does
// (issue #2286), also what the voice rule alone would keep.
func TestVoiceGrantKeepsThePermissionsRule(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	// An owner's agent, so nothing is above its sponsor's ceiling.
	bot := f.agentOf(t, "owned", f.owner.ID)
	cred := f.issue(t, f.op.ID, 0, bot.ID)
	req := withVoiceJoin(voiceReq(f.c.ID, schema.ChannelPermissionVoiceListen))
	req.Capabilities = append(req.Capabilities, schema.CapabilityAdminAct)
	req.Channels = append(req.Channels, rw(f.scope.ID))
	req.Permissions = []schema.Permission{schema.PermReadAuditLog}
	req.Admin = &schema.AgentAdminV1{ApprovalChannelID: f.scope.ID}
	_, _, revoked, err := f.s.PutAgentManifestRevoking(ctx, f.ownerA, bot.ID, req)
	mustDo(t, err)
	if f.live(t, "credentials", cred) || !slices.Equal(revoked, []int64{cred}) {
		t.Errorf("credential live %v, revoked %v; want it ended once", f.live(t, "credentials", cred), revoked)
	}
}

// TestVoiceGrantRevocationIsOneTransaction: when a revocation fails, the
// grant is not stored and nothing is revoked.
func TestVoiceGrantRevocationIsOneTransaction(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	cred := f.issue(t, f.op2.ID, 0, f.agent.ID)
	f.mustExec(t, `CREATE TRIGGER fail_access_audit BEFORE INSERT ON audit_events WHEN NEW.action = 'agent_access_revoked'
		BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	req := voiceReq(f.c.ID, schema.ChannelPermissionVoiceListen)
	if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, req); err == nil {
		t.Fatal("the write succeeded, want the injected failure")
	}
	if _, had := f.manifestOf(t); had || !f.live(t, "credentials", cred) {
		t.Errorf("manifest stored %v, credential live %v; want neither changed", had, f.live(t, "credentials", cred))
	}
	f.mustExec(t, "DROP TRIGGER fail_access_audit")
	_, _, err := f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, req)
	mustDo(t, err)
	if f.live(t, "credentials", cred) {
		t.Error("the credential outlived the write once it went through")
	}
}

// TestVoiceGrantRaces: the rule reads the writer and the stored manifest
// under the write lock. Whichever write comes first, a voice grant is stored
// only by somebody who was an owner then, or was stored already.
func TestVoiceGrantRaces(t *testing.T) {
	ctx := context.Background()
	listen := schema.ChannelPermissionVoiceListen
	race := func(a, b func() error) (errA, errB error) {
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() { defer wg.Done(); <-start; errA = a() }()
		go func() { defer wg.Done(); <-start; errB = b() }()
		close(start)
		wg.Wait()
		return errA, errB
	}
	// first is the id of the first audit row of action by actor, 0 if none.
	first := func(t *testing.T, f *scopeFixture, action, actor string) int64 {
		for _, e := range auditRowsOf(t, f.s, action) {
			if e.Actor == actor {
				return e.ID
			}
		}
		return 0
	}
	// The round is in the name so that no two are alike: Go would tell them
	// apart with a "#", which ends a database's path.
	for i := range 8 {
		t.Run(fmt.Sprintf("an owner loses the mark/%d", i), func(t *testing.T) {
			f := newScopeFixture(t)
			writer, no := principalActor(f.owner2.ID), false
			put, demote := race(
				func() error {
					_, _, err := f.s.PutAgentManifest(ctx, writer, f.agent.ID, voiceReq(f.c.ID, listen))
					return err
				},
				func() error {
					_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.owner2.ID, RoleOperator, &no)
					return err
				})
			mustDo(t, demote)
			var lost int64
			mustDo(t, f.s.db.QueryRow("SELECT MAX(id) FROM audit_events WHERE subject = ? AND action LIKE '%role%'", writer).Scan(&lost))
			wrote := first(t, f, "manifest_created", writer)
			m, _ := f.manifestOf(t)
			switch {
			case put == nil && (wrote == 0 || wrote > lost || !m.AllowsChannel(f.c.ID, listen)):
				t.Errorf("the write (row %d) went through after the mark was lost (row %d)", wrote, lost)
			case put != nil && (!errors.Is(put, ErrManifestWidenNotPermitted) || m.AllowsChannel(f.c.ID, listen)):
				t.Errorf("write = %v, manifest %+v; want refused and not stored", put, m)
			}
		})
		t.Run(fmt.Sprintf("an operator writes what the owner is writing/%d", i), func(t *testing.T) {
			f := newScopeFixture(t)
			f.hostWrites(t, voiceReq(f.c.ID))
			writer := principalActor(f.op2.ID)
			ownerErr, opErr := race(
				func() error {
					_, _, err := f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, voiceReq(f.c.ID, listen))
					return err
				},
				func() error {
					_, _, err := f.s.PutAgentManifest(ctx, writer, f.agent.ID, voiceReq(f.c.ID, listen))
					return err
				})
			mustDo(t, ownerErr)
			byOwner, byOp := first(t, f, "manifest_replaced", f.ownerA), first(t, f, "manifest_replaced", writer)
			if opErr == nil && byOp < byOwner || opErr != nil && !errors.Is(opErr, ErrManifestWidenNotPermitted) {
				t.Errorf("the operator's write = %v (row %d), the owner's row %d; want it refused unless the owner's came first", opErr, byOp, byOwner)
			}
		})
	}
}

// heldVoiceRequest is a scope request adding voice as v0.1.0-alpha.34 could
// store it (issue #3543): that version had the voice grants (#3240) and asked
// of the sponsor only what it asks for a post, so an owner's write on a
// credential an operator, f.op, made was held whatever voice it added. This
// version refuses it above the ceiling, so an ordinary write is held and the
// row's manifest is then set to voice, encoded as every version encodes it.
// It returns the approval.
func (f *scopeFixture) heldVoiceRequest(t *testing.T, voice schema.PutAgentManifestRequestV1) int64 {
	t.Helper()
	acting := WithActingCredential(context.Background(), f.credOf(t, f.owner.ID, f.op.ID))
	approval := f.raise(t, acting, f.owner, grantReq(rw(f.c.ID), rw(f.d.ID)))
	raw, err := marshalStored(voice)
	mustDo(t, err)
	_, err = f.s.db.Exec("UPDATE agent_scope_requests SET manifest = ? WHERE approval_id = ?", raw, approval)
	mustDo(t, err)
	return approval
}

// TestVoiceGrantsAboveTheCeilingAtApply: applying an approved request whose
// voice the sponsor could not give now writes nothing, whoever approved it
// (issues #3543 and #3247). The request is voided over_ceiling once, whole: an
// ordinary grant beside the voice is not given either. With an owner as the
// sponsor there is no ceiling, and the same request is applied, once.
func TestVoiceGrantsAboveTheCeilingAtApply(t *testing.T) {
	ctx := context.Background()
	was := func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
		return grantReq(schema.ChannelGrant{ChannelID: f.c.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
	}
	listen, talk := schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk
	for _, above := range []struct {
		name string
		// of is what the request asks; lose what the sponsor loses once it
		// is approved.
		of   func(f *scopeFixture) schema.PutAgentManifestRequestV1
		lose func(t *testing.T, f *scopeFixture)
	}{
		{name: "voice.join and no voice grant", of: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(was(f)) }},
		{name: "listen where the sponsor is not", of: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.outside.ID, listen) }},
		{name: "talk where the sponsor is by standing", of: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.standing.ID, talk) }},
		{name: "beside an ordinary grant and one in the ceiling", of: func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
			r := withVoiceJoin(voiceReq(f.c.ID, listen, talk))
			r.Channels = append(r.Channels, rw(f.d.ID), voiceReq(f.outside.ID, talk).Channels[0])
			return r
		}},
		{name: "the sponsor's voice switched off since", of: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.c.ID, listen) },
			lose: func(t *testing.T, f *scopeFixture) {
				_, err := f.s.SetVoiceAllowed(ctx, f.ownerA, f.owner.ID, f.op.ID, false)
				mustDo(t, err)
			}},
		{name: "the sponsor removed from the channel since", of: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.d.ID, talk) },
			lose: func(t *testing.T, f *scopeFixture) {
				_, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.d.ID, f.op.ID, f.owner.ID)
				mustDo(t, err)
			}},
	} {
		for _, owned := range []bool{false, true} {
			for _, approver := range []struct {
				name string
				id   func(f *scopeFixture) int64
			}{
				{"an operator approves", func(f *scopeFixture) int64 { return f.op2.ID }},
				{"an owner approves", func(f *scopeFixture) int64 { return f.owner.ID }},
			} {
				t.Run(fmt.Sprintf("%s/owner sponsors %v/%s", above.name, owned, approver.name), func(t *testing.T) {
					f := newScopeFixture(t)
					if owned {
						f.ownerSponsors(t)
					}
					f.hostWrites(t, was(f))
					before, _ := f.manifestOf(t)
					req := above.of(f)
					approval := f.heldVoiceRequest(t, req)
					if err := f.decide(t, approval, approver.id(f), AgentScopeApproveOption); err != nil {
						t.Fatalf("decide: %v", err)
					}
					if above.lose != nil {
						above.lose(t, f)
					}
					id := f.requestOf(t, approval).ID
					if owned {
						_, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op2.ID), f.op2.ID, id)
						mustDo(t, err)
						if after, _ := f.manifestOf(t); len(addedVoiceGrants(&after, req)) != 0 {
							t.Errorf("manifest = %+v, want the request's voice", after)
						}
						if _, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op2.ID), f.op2.ID, id); !errors.Is(err, ErrApprovalAlreadyRun) {
							t.Errorf("a second apply = %v, want ErrApprovalAlreadyRun", err)
						}
						return
					}
					// Final: whoever applies it, and however often, the
					// answer is the same.
					for _, caller := range []int64{f.op2.ID, f.owner.ID, 0} {
						actor := "system"
						if caller != 0 {
							actor = principalActor(caller)
						}
						_, err := f.s.ApplyAgentScopeRequest(ctx, actor, caller, id)
						var voided *AgentScopeRequestVoidedError
						if !errors.As(err, &voided) || voided.Reason != schema.AgentScopeVoidOverCeiling {
							t.Fatalf("apply by %s = %v, want voided over_ceiling", actor, err)
						}
					}
					if after, _ := f.manifestOf(t); !reflect.DeepEqual(after, before) {
						t.Errorf("a voided apply wrote the manifest: %+v -> %+v", before, after)
					}
					if got := f.requestOf(t, approval); got.State != schema.AgentScopeRequestVoided || got.VoidReason != schema.AgentScopeVoidOverCeiling {
						t.Errorf("request = %s %s, want voided over_ceiling", got.State, got.VoidReason)
					}
					want := fmt.Sprintf("request=%d approval=%d reason=over_ceiling", id, approval)
					if rows := auditRowsOf(t, f.s, schema.AuditActionAgentScopeVoided); len(rows) != 1 || rows[0].Detail != want || rows[0].Actor != principalActor(f.op2.ID) {
						t.Errorf("agent_scope_voided rows = %+v, want one, %q", rows, want)
					}
					if rows := auditRowsOf(t, f.s, schema.AuditActionAgentScopeApplied); len(rows) != 0 {
						t.Errorf("agent_scope_applied rows = %+v, want none", rows)
					}
				})
			}
		}
	}
}

// TestScopeRequestKeepingVoiceApplied: a request that adds no voice grant is
// applied as before, for an agent with none and for one that already has the
// voice grants the request repeats.
func TestScopeRequestKeepingVoiceApplied(t *testing.T) {
	ctx := context.Background()
	both := []schema.ChannelPermission{schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk}
	for _, voice := range []bool{false, true} {
		for _, owned := range []bool{false, true} {
			t.Run(fmt.Sprintf("voice stored %v/owner sponsors %v", voice, owned), func(t *testing.T) {
				f := newScopeFixture(t)
				if owned {
					f.ownerSponsors(t)
				}
				req := grantReq(schema.ChannelGrant{ChannelID: f.c.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})
				if voice {
					req = withVoiceJoin(voiceReq(f.c.ID, both...))
				}
				f.hostWrites(t, req)
				req.Channels = append(req.Channels, rw(f.d.ID))
				acting := WithActingCredential(ctx, f.credOf(t, f.owner.ID, f.op.ID))
				approval := f.raise(t, acting, f.owner, req)
				if err := f.decide(t, approval, f.op2.ID, AgentScopeApproveOption); err != nil {
					t.Fatalf("decide: %v", err)
				}
				res, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op2.ID), f.op2.ID, f.requestOf(t, approval).ID)
				if err != nil || res.Request.State != schema.AgentScopeRequestApplied {
					t.Fatalf("apply = %+v, %v; want applied", res.Request, err)
				}
				m, _ := f.manifestOf(t)
				if !m.AllowsChannel(f.d.ID, schema.ChannelPermissionPost) {
					t.Error("the approved grant was not written")
				}
				if m.Allows(schema.CapabilityVoiceJoin) != voice || m.AllowsChannel(f.c.ID, both[0]) != voice || m.AllowsChannel(f.c.ID, both[1]) != voice {
					t.Errorf("voice after the apply = %+v, want it as it was (%v)", m, voice)
				}
			})
		}
	}
}

// A voice grant an owner stored is not asked again: the sponsor's later
// write that keeps it and narrows something else goes through.
func TestVoiceChannelGrantStoredByOwnerKept(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	both := []schema.ChannelPermission{schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk}
	if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, voiceReq(f.c.ID, append([]schema.ChannelPermission{schema.ChannelPermissionPost}, both...)...)); err != nil {
		t.Fatalf("owner writes: %v", err)
	}
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op.ID), f.agent.ID, voiceReq(f.c.ID, both...)); err != nil {
		t.Fatalf("sponsor narrows, keeping the voice grants: %v", err)
	}
	m, _ := f.manifestOf(t)
	if m.AllowsChannel(f.c.ID, schema.ChannelPermissionPost) {
		t.Error("the narrowing did not drop post")
	}
	for _, p := range both {
		if !m.AllowsChannel(f.c.ID, p) {
			t.Errorf("the owner's %s was dropped", p)
		}
	}
}
