package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// The voice channel grants are owner-only in B4 (issue #3240; 03-design.md
// §5.2, Q7), as voice.join is: a sponsor who is not an owner is refused
// voice_listen and voice_talk at write, and a held scope request carrying
// them is voided at apply, writing nothing. An owner and the host store
// them, and one already stored is not asked again.

func voiceReq(channelID int64, perms ...schema.ChannelPermission) schema.PutAgentManifestRequestV1 {
	req := grantReq(schema.ChannelGrant{ChannelID: channelID, Permissions: append([]schema.ChannelPermission{schema.ChannelPermissionRead}, perms...)})
	return req
}

func TestVoiceChannelGrantsOwnerOnly(t *testing.T) {
	ctx := context.Background()
	for _, perm := range []schema.ChannelPermission{schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk} {
		for _, tt := range []struct {
			name   string
			writer func(f *scopeFixture) string
			stored bool
		}{
			{name: "the sponsor, not an owner", writer: func(f *scopeFixture) string { return principalActor(f.op.ID) }},
			{name: "a manage_members holder, not an owner", writer: func(f *scopeFixture) string { return principalActor(f.op2.ID) }},
			{name: "an owner", writer: func(f *scopeFixture) string { return f.ownerA }, stored: true},
			{name: "the host", writer: func(*scopeFixture) string { return "system" }, stored: true},
		} {
			t.Run(string(perm)+"/"+tt.name, func(t *testing.T) {
				f := newScopeFixture(t)
				_, _, err := f.s.PutAgentManifest(ctx, tt.writer(f), f.agent.ID, voiceReq(f.c.ID, perm))
				m, had := f.manifestOf(t)
				if tt.stored {
					if err != nil {
						t.Fatalf("write = %v, want stored", err)
					}
					if !had || !m.AllowsChannel(f.c.ID, perm) {
						t.Fatalf("manifest = %+v, want %s in channel %d", m, perm, f.c.ID)
					}
					return
				}
				var exceeds *DelegationExceedsSponsorError
				switch {
				case errors.As(err, &exceeds):
					if exceeds.Grant.ChannelID != f.c.ID || exceeds.Grant.ChannelPermission != perm {
						t.Errorf("refused grant = %+v, want %s in channel %d", exceeds.Grant, perm, f.c.ID)
					}
				case errors.Is(err, ErrManifestWidenNotPermitted):
					// A writer who may not widen at all is refused first.
				default:
					t.Fatalf("write = %v, want a refusal", err)
				}
				if had && m.AllowsChannel(f.c.ID, perm) {
					t.Errorf("a refused write stored %s", perm)
				}
			})
		}
	}
}

// A held request raised before the rule (an older binary's pending row) and
// approved by a manage_members holder is voided at apply: apply re-runs the
// ceiling as the sponsor's own write, so the grant is refused there too.
func TestVoiceChannelGrantsRefusedAtApply(t *testing.T) {
	ctx := context.Background()
	for _, perm := range []schema.ChannelPermission{schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk} {
		t.Run(string(perm), func(t *testing.T) {
			f := newScopeFixture(t)
			approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
			// The stored request now carries the voice grant, as one raised
			// before the rule would.
			withVoice := grantReq(schema.ChannelGrant{ChannelID: f.c.ID, Permissions: []schema.ChannelPermission{
				schema.ChannelPermissionRead, schema.ChannelPermissionPost, perm,
			}})
			raw, err := json.Marshal(withVoice)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.db.Exec("UPDATE agent_scope_requests SET manifest = ? WHERE approval_id = ?", string(raw), approval); err != nil {
				t.Fatal(err)
			}
			if err := f.decide(t, approval, f.op2.ID, AgentScopeApproveOption); err != nil {
				t.Fatalf("op2 decides: %v", err)
			}
			req := f.requestOf(t, approval)
			before, had := f.manifestOf(t)
			_, err = f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op.ID), f.op.ID, req.ID)
			var voided *AgentScopeRequestVoidedError
			if !errors.As(err, &voided) || voided.Reason != schema.AgentScopeVoidOverCeiling {
				t.Fatalf("apply = %v, want voided over_ceiling", err)
			}
			after, has := f.manifestOf(t)
			if has != had || (had && after.UpdatedAt != before.UpdatedAt) {
				t.Error("a voided apply wrote the manifest")
			}
			if has && after.AllowsChannel(f.c.ID, perm) {
				t.Errorf("the voided apply stored %s", perm)
			}
		})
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
