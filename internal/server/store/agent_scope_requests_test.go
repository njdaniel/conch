package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Agent scope re-approval in the store (Permissions V2 B5g, issue #3151): a
// widening by anyone but an owner or the host is held, raised as a gated
// approval, decided by a manage_members holder who is no party to it, and
// applied once from the stored row.

// scopeFixture is ceilingFixture with an agent sponsored by op (an ordinary
// member of c and d) and an agent-scope approval channel, "scope", in which
// the owner and op2 (an operator, so a manage_members holder) may decide.
type scopeFixture struct {
	*ceilingFixture
	agent Principal
	scope Channel
}

func newScopeFixture(t *testing.T) *scopeFixture {
	t.Helper()
	ctx := context.Background()
	f := &scopeFixture{ceilingFixture: newCeilingFixture(t)}
	f.agent = f.agentOf(t, "bot", f.op.ID)
	var err error
	if f.scope, err = f.s.CreateChannel(ctx, "scope"); err != nil {
		t.Fatal(err)
	}
	yes := true
	for _, id := range []int64{f.owner.ID, f.op2.ID, f.op.ID} {
		if _, err := f.s.PutChannelMember(ctx, "system", f.scope.ID, id, 0, &yes); err != nil {
			t.Fatal(err)
		}
	}
	f.nameScope(t, f.scope.ID)
	return f
}

func (f *scopeFixture) nameScope(t *testing.T, channelID int64) {
	t.Helper()
	if _, err := f.s.PutAgentSettings(context.Background(), f.ownerA, schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &channelID}); err != nil {
		t.Fatalf("name the agent-scope channel %d: %v", channelID, err)
	}
}

// raise has writer write req as a held write and raises its request, as the
// manifest route does; it returns the request's approval.
func (f *scopeFixture) raise(t *testing.T, ctx context.Context, writer Principal, req schema.PutAgentManifestRequestV1) int64 {
	t.Helper()
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(writer.ID), f.agent.ID, req); !errors.Is(err, ErrAgentScopeRequestNeeded) {
		t.Fatalf("held write = %v, want ErrAgentScopeRequestNeeded", err)
	}
	params := f.scopeParams(writer.ID, req)
	// The channel named now, which a test may have changed.
	if ch, on, err := f.s.AgentScopeChannel(ctx); err != nil || !on {
		t.Fatalf("agent-scope channel = %d, %v, %v", ch, on, err)
	} else {
		params.ChannelID = ch
	}
	a, err := f.s.CreateApproval(ctx, params)
	if err != nil {
		t.Fatalf("raise: %v", err)
	}
	return a.ID
}

func (f *scopeFixture) scopeParams(writerID int64, req schema.PutAgentManifestRequestV1) ApprovalParams {
	now := time.Now()
	return ApprovalParams{
		RequesterID: writerID, ChannelID: f.scope.ID, Title: "x", Body: "x",
		Options: []schema.Option{
			{ID: AgentScopeApproveOption, Label: "Approve", Kind: schema.OptionKindApprove},
			{ID: AgentScopeRefuseOption, Label: "Refuse", Kind: schema.OptionKindReject},
		},
		Deadline: now.Add(time.Hour), GraceDeadline: now.Add(2 * time.Hour), Quorum: 1, Origin: PostingAuthenticated,
		AgentScopeRequest: &AgentScopeRequestParams{AgentID: f.agent.ID, Request: req,
			Compose: func(fa AgentScopeRequestFacts) (string, string) {
				keys := make([]string, len(fa.Added))
				for i, e := range fa.Added {
					keys[i] = e.Key
				}
				return "widen " + fa.AgentName, strings.Join(keys, ",")
			}},
	}
}

// decide has id decide approval with option, with a credential of its own.
func (f *scopeFixture) decide(t *testing.T, approval, id int64, option string) error {
	t.Helper()
	cred, _, err := f.s.CreateCredential(context.Background(), "system", id, "own", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = f.s.CastMemberDecision(WithDecidingCredential(context.Background(), cred.ID, time.Now), approval, id, option, "decided in a test")
	return err
}

func (f *scopeFixture) requestOf(t *testing.T, approval int64) schema.AgentScopeRequestV1 {
	t.Helper()
	r, err := f.s.AgentScopeRequestByApproval(context.Background(), approval)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *scopeFixture) manifestOf(t *testing.T) (schema.AgentManifestV1, bool) {
	t.Helper()
	m, err := f.s.AgentManifestByPrincipal(context.Background(), f.agent.ID)
	if errors.Is(err, ErrNotFound) {
		return schema.AgentManifestV1{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return m, true
}

// TestAgentScopeWriteModes is decision D-B5-3 at write: who widens directly,
// what is held, and what is refused before any approval.
func TestAgentScopeWriteModes(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// setup runs first (a stored manifest, a cleared channel); write
		// returns the writer and the request.
		setup func(t *testing.T, f *scopeFixture)
		write func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1)
		want  error // nil: applied
		// direct is whether an agent_scope_applied direct=owner row is
		// written.
		direct bool
	}{
		{name: "(b) the sponsor's first manifest is held",
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return principalActor(f.op.ID), grantReq(rw(f.c.ID))
			}, want: ErrAgentScopeRequestNeeded},
		{name: "(a) an owner's widening applies directly, audited",
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return f.ownerA, grantReq(rw(f.c.ID))
			}, direct: true},
		{name: "(c) the host's widening applies directly",
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return "system", grantReq(rw(f.c.ID))
			}},
		{name: "the sponsor narrows: applies at once",
			setup: func(t *testing.T, f *scopeFixture) { f.hostWrites(t, grantReq(rw(f.c.ID), rw(f.d.ID))) },
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return principalActor(f.op.ID), grantReq(rw(f.c.ID))
			}},
		{name: "another operator narrows: applies at once",
			setup: func(t *testing.T, f *scopeFixture) { f.hostWrites(t, grantReq(rw(f.c.ID), rw(f.d.ID))) },
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return principalActor(f.op2.ID), grantReq(rw(f.d.ID))
			}},
		{name: "(d) a write that widens and narrows is held whole",
			setup: func(t *testing.T, f *scopeFixture) { f.hostWrites(t, grantReq(rw(f.c.ID))) },
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return principalActor(f.op.ID), grantReq(rw(f.d.ID))
			}, want: ErrAgentScopeRequestNeeded},
		{name: "a loosened rate limit is a widening",
			setup: func(t *testing.T, f *scopeFixture) {
				req := grantReq(rw(f.c.ID))
				req.RateLimits = []schema.RateLimit{{Capability: schema.CapabilityMessagesPost, Max: 5, WindowSeconds: 60}}
				f.hostWrites(t, req)
			},
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				req := grantReq(rw(f.c.ID))
				req.RateLimits = []schema.RateLimit{{Capability: schema.CapabilityMessagesPost, Max: 6, WindowSeconds: 60}}
				return principalActor(f.op.ID), req
			}, want: ErrAgentScopeRequestNeeded},
		{name: "a widening above the ceiling is refused before any approval",
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return principalActor(f.op.ID), grantReq(rw(f.outside.ID))
			}, want: &DelegationExceedsSponsorError{}},
		{name: "no agent-scope channel: a widening is refused",
			setup: func(t *testing.T, f *scopeFixture) { f.nameScope(t, 0) },
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return principalActor(f.op.ID), grantReq(rw(f.c.ID))
			}, want: ErrAgentScopeRequestsOff},
		{name: "no agent-scope channel: a narrowing still applies",
			setup: func(t *testing.T, f *scopeFixture) {
				f.hostWrites(t, grantReq(rw(f.c.ID), rw(f.d.ID)))
				f.nameScope(t, 0)
			},
			write: func(f *scopeFixture) (string, schema.PutAgentManifestRequestV1) {
				return principalActor(f.op.ID), grantReq(rw(f.c.ID))
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			before, had := f.manifestOf(t)
			writer, req := tt.write(f)
			_, _, err := f.s.PutAgentManifest(ctx, writer, f.agent.ID, req)
			var exceeds, wantExceeds *DelegationExceedsSponsorError
			switch {
			case tt.want == nil:
				if err != nil {
					t.Fatalf("err = %v, want applied", err)
				}
				after, ok := f.manifestOf(t)
				if !ok || len(after.Channels) != len(req.Channels) {
					t.Errorf("manifest = %+v, want the write's", after)
				}
			case errors.As(tt.want, &wantExceeds):
				if !errors.As(err, &exceeds) {
					t.Fatalf("err = %v, want DelegationExceedsSponsorError", err)
				}
			default:
				if !errors.Is(err, tt.want) {
					t.Fatalf("err = %v, want %v", err, tt.want)
				}
			}
			if tt.want != nil {
				after, has := f.manifestOf(t)
				if has != had || (had && after.UpdatedAt != before.UpdatedAt) {
					t.Errorf("a refused or held write changed the manifest: %+v -> %+v", before, after)
				}
			}
			rows := auditRowsOf(t, f.s, schema.AuditActionAgentScopeApplied)
			if got := len(rows) == 1 && rows[0].Detail == "direct=owner"; got != tt.direct {
				t.Errorf("agent_scope_applied rows = %+v, want direct=owner %v", rows, tt.direct)
			}
			if approvals, err := f.s.ListOpenApprovals(ctx); err != nil || len(approvals) != 0 {
				t.Errorf("a write raised an approval by itself: %+v (%v)", approvals, err)
			}
		})
	}
}

func (f *scopeFixture) hostWrites(t *testing.T, req schema.PutAgentManifestRequestV1) {
	t.Helper()
	if _, _, err := f.s.PutAgentManifest(context.Background(), "system", f.agent.ID, req); err != nil {
		t.Fatalf("host write: %v", err)
	}
}

// TestAgentScopeRequestApply is the apply's table (D-B5-3 (e), I9 (f)): what
// runs once from the stored row, and what voids the request first.
func TestAgentScopeRequestApply(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// between runs after the approval and before the apply.
		between func(t *testing.T, f *scopeFixture)
		option  string // "" approves
		want    error  // nil: applied
		void    schema.AgentScopeVoidReason
	}{
		{name: "approved: applied once"},
		{name: "refused: nothing applies", option: AgentScopeRefuseOption, want: ErrApprovalNotApproved},
		{name: "the manifest changed: voided stale", void: schema.AgentScopeVoidStale,
			between: func(t *testing.T, f *scopeFixture) { f.hostWrites(t, grantReq(rw(f.d.ID))) }},
		{name: "the sponsor lost the ceiling: voided over_ceiling", void: schema.AgentScopeVoidOverCeiling,
			between: func(t *testing.T, f *scopeFixture) {
				if _, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a reassignment: voided sponsor_changed", void: schema.AgentScopeVoidSponsorChanged,
			between: func(t *testing.T, f *scopeFixture) {
				if _, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, f.agent.ID, f.owner2.ID); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a pause: voided paused", void: schema.AgentScopeVoidPaused,
			between: func(t *testing.T, f *scopeFixture) {
				if _, err := f.s.DisablePrincipal(ctx, f.ownerA, f.agent.ID); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "the approver lost manage_members: refused, still approved", want: ErrAgentScopeAuthorityLost,
			between: func(t *testing.T, f *scopeFixture) {
				if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op2.ID, RoleMember, nil); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
			option := tt.option
			if option == "" {
				option = AgentScopeApproveOption
			}
			if err := f.decide(t, approval, f.op2.ID, option); err != nil {
				t.Fatalf("op2 decides: %v", err)
			}
			if tt.between != nil {
				tt.between(t, f)
			}
			req := f.requestOf(t, approval)
			before, had := f.manifestOf(t)
			res, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op.ID), f.op.ID, req.ID)
			var voided *AgentScopeRequestVoidedError
			switch {
			case tt.void != "":
				if !errors.As(err, &voided) || voided.Reason != tt.void {
					t.Fatalf("apply = %v, want voided %s", err, tt.void)
				}
				if got := f.requestOf(t, approval); got.State != schema.AgentScopeRequestVoided || got.VoidReason != tt.void {
					t.Errorf("request = %s %s, want voided %s", got.State, got.VoidReason, tt.void)
				}
				if rows := auditRowsOf(t, f.s, schema.AuditActionAgentScopeVoided); len(rows) != 1 || !strings.Contains(rows[0].Detail, "reason="+string(tt.void)) {
					t.Errorf("agent_scope_voided rows = %+v", rows)
				}
			case tt.want != nil:
				if !errors.Is(err, tt.want) {
					t.Fatalf("apply = %v, want %v", err, tt.want)
				}
			default:
				if err != nil {
					t.Fatalf("apply = %v", err)
				}
				if res.Request.State != schema.AgentScopeRequestApplied || !res.Manifest.AllowsChannel(f.c.ID, schema.ChannelPermissionPost) {
					t.Fatalf("applied = %+v", res)
				}
				// Once: a second apply is refused and writes nothing.
				m1, _ := f.manifestOf(t)
				if _, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op.ID), f.op.ID, req.ID); !errors.Is(err, ErrApprovalAlreadyRun) {
					t.Errorf("second apply = %v, want ErrApprovalAlreadyRun", err)
				}
				if m2, _ := f.manifestOf(t); m2.UpdatedAt != m1.UpdatedAt {
					t.Error("the second apply wrote the manifest")
				}
				rows := auditRowsOf(t, f.s, schema.AuditActionAgentScopeApplied)
				if len(rows) != 1 || !strings.Contains(rows[0].Detail, fmt.Sprintf("approved_by=principal:%d", f.op2.ID)) {
					t.Errorf("agent_scope_applied rows = %+v", rows)
				}
				return
			}
			// Nothing applied, unless a step between wrote it.
			if tt.void != schema.AgentScopeVoidStale {
				after, has := f.manifestOf(t)
				if has != had || (had && after.UpdatedAt != before.UpdatedAt) {
					t.Errorf("a refused apply wrote the manifest")
				}
			}
		})
	}
}

// A narrowing write voids the agent's open requests at once, so the card
// shows the request is gone before anyone decides it.
func TestAgentScopeNarrowingVoidsOpenRequests(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	f.hostWrites(t, grantReq(rw(f.c.ID)))
	approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID), rw(f.d.ID)))
	if _, _, err := f.s.PutAgentManifest(ctx, principalActor(f.op2.ID), f.agent.ID, grantReq()); err != nil {
		t.Fatalf("narrowing write: %v", err)
	}
	if got := f.requestOf(t, approval); got.State != schema.AgentScopeRequestVoided || got.VoidReason != schema.AgentScopeVoidStale {
		t.Errorf("request after the narrowing = %s %s, want voided stale", got.State, got.VoidReason)
	}
}

// TestAgentScopeDeciders is the decider rule of the gate (ADR-010 amendment
// item 4): no party decides unless an owner, no credential a party issued
// decides, and the decider needs manage_members.
func TestAgentScopeDeciders(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		decide func(t *testing.T, f *scopeFixture, approval int64) error
		want   error // nil: resolves
	}{
		{"the writer, who is the sponsor", func(t *testing.T, f *scopeFixture, approval int64) error {
			return f.decide(t, approval, f.op.ID, AgentScopeApproveOption)
		}, ErrSelfDecision},
		{"the sponsor standing alone", func(t *testing.T, f *scopeFixture, approval int64) error {
			// The row names op2 as the writer, so op is the sponsor only.
			if _, err := f.s.db.ExecContext(ctx, "UPDATE agent_scope_requests SET requested_by = ? WHERE approval_id = ?", f.op2.ID, approval); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.db.ExecContext(ctx, "UPDATE approvals SET requester_id = ? WHERE id = ?", f.op2.ID, approval); err != nil {
				t.Fatal(err)
			}
			return f.decide(t, approval, f.op.ID, AgentScopeApproveOption)
		}, ErrSelfDecision},
		{"a decider without manage_members", func(t *testing.T, f *scopeFixture, approval int64) error {
			yes := true
			if _, err := f.s.PutChannelMember(ctx, "system", f.scope.ID, f.alice.ID, 0, &yes); err != nil {
				t.Fatal(err)
			}
			return f.decide(t, approval, f.alice.ID, AgentScopeApproveOption)
		}, ErrDecisionNeedsPermission},
		{"a credential the sponsor issued", func(t *testing.T, f *scopeFixture, approval int64) error {
			cred, _, err := f.s.CreateCredential(ctx, principalActor(f.op.ID), f.op2.ID, "made by the sponsor", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = f.s.CastMemberDecision(WithDecidingCredential(ctx, cred.ID, time.Now), approval, f.op2.ID, AgentScopeApproveOption, "decided in a test")
			return err
		}, ErrActAsDecision},
		{"a manage_members holder who is no party", func(t *testing.T, f *scopeFixture, approval int64) error {
			return f.decide(t, approval, f.op2.ID, AgentScopeApproveOption)
		}, nil},
		{"an owner", func(t *testing.T, f *scopeFixture, approval int64) error {
			return f.decide(t, approval, f.owner.ID, AgentScopeApproveOption)
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
			err := tt.decide(t, f, approval)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("decide = %v, want resolved", err)
				}
				if got := f.requestOf(t, approval); got.State != schema.AgentScopeRequestApproved {
					t.Errorf("state = %s, want approved", got.State)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("decide = %v, want %v", err, tt.want)
			}
			if got := f.requestOf(t, approval); got.State != schema.AgentScopeRequestPending {
				t.Errorf("state after the refusal = %s, want pending", got.State)
			}
		})
	}
}

// TestAgentScopeRequestRaise: what the request's transaction checks and
// records, and the card's elements.
func TestAgentScopeRequestRaise(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
	a, err := f.s.ApprovalByID(ctx, approval)
	if err != nil {
		t.Fatal(err)
	}
	wantBody := fmt.Sprintf("capability:messages.read,capability:messages.post,channel:%d/read,channel:%d/post", f.c.ID, f.c.ID)
	if a.Title != "widen bot" || a.Body != wantBody || a.ChannelID != f.scope.ID || a.RequesterID != f.op.ID {
		t.Errorf("approval = %q %q in %d by %d", a.Title, a.Body, a.ChannelID, a.RequesterID)
	}
	r := f.requestOf(t, approval)
	if r.SponsorID != f.op.ID || r.RequestedBy != f.op.ID || r.AgentID != f.agent.ID || r.State != schema.AgentScopeRequestPending || r.Validate() != nil {
		t.Errorf("request = %+v", r)
	}
	rows := auditRowsOf(t, f.s, schema.AuditActionAgentScopeRequested)
	if len(rows) != 1 || rows[0].Subject != approvalSubject(approval) || !strings.Contains(rows[0].Detail, "adds="+wantBody) {
		t.Errorf("agent_scope_requested rows = %+v", rows)
	}
	// The request's own transaction refuses a write that is no longer held
	// and one raised in a channel no longer named.
	if _, err := f.s.CreateApproval(ctx, f.scopeParams(f.owner.ID, grantReq(rw(f.c.ID)))); !errors.Is(err, ErrAgentScopeRequestNotNeeded) {
		t.Errorf("an owner's raise = %v, want ErrAgentScopeRequestNotNeeded", err)
	}
	other, err := f.s.CreateChannel(ctx, "other-scope")
	if err != nil {
		t.Fatal(err)
	}
	f.nameScope(t, other.ID)
	if _, err := f.s.CreateApproval(ctx, f.scopeParams(f.op.ID, grantReq(rw(f.c.ID)))); !errors.Is(err, ErrAgentScopeChannelChanged) {
		t.Errorf("a raise in the old channel = %v, want ErrAgentScopeChannelChanged", err)
	}
}

// TestAgentScopeChannelSetting: naming the channel is refused while a
// decider there lacks manage_members, and by anyone without
// change_server_settings; and a decider gaining can_decide concurrently
// never lands after a successful naming unchecked.
func TestAgentScopeChannelSetting(t *testing.T) {
	ctx := context.Background()
	t.Run("rules", func(t *testing.T) {
		f := newScopeFixture(t)
		ch, err := f.s.CreateChannel(ctx, "deciders")
		if err != nil {
			t.Fatal(err)
		}
		yes := true
		if _, err := f.s.PutChannelMember(ctx, "system", ch.ID, f.alice.ID, 0, &yes); err != nil {
			t.Fatal(err)
		}
		id := ch.ID
		var lacking *DeciderLacksManageMembersError
		if _, err := f.s.PutAgentSettings(ctx, f.ownerA, schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &id}); !errors.As(err, &lacking) {
			t.Errorf("naming with alice deciding = %v, want DeciderLacksManageMembersError", err)
		}
		if _, err := f.s.PutAgentSettings(ctx, principalActor(f.op.ID), schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &id}); !errors.Is(err, ErrPermissionDenied) {
			t.Errorf("an operator without change_server_settings = %v, want ErrPermissionDenied", err)
		}
		if _, err := f.s.PutAgentSettings(ctx, principalActor(f.agent.ID), schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &id}); !errors.Is(err, ErrManifestActorNotHuman) {
			t.Errorf("an agent = %v, want ErrManifestActorNotHuman", err)
		}
		if got, err := f.s.AgentSettings(ctx); err != nil || got.ScopeRequestChannelID == nil || *got.ScopeRequestChannelID != f.scope.ID {
			t.Errorf("settings = %+v, %v; want the scope channel still", got, err)
		}
		rows := auditRowsOf(t, f.s, schema.AuditActionAgentScopeChannelSet)
		if len(rows) != 1 || rows[0].Detail != fmt.Sprintf("channel=none->%d", f.scope.ID) {
			t.Errorf("agent_scope_channel_set rows = %+v", rows)
		}
	})
	t.Run("race with a decider gaining can_decide", func(t *testing.T) {
		for range 10 {
			f := newScopeFixture(t)
			ch, err := f.s.CreateChannel(ctx, "racing")
			if err != nil {
				t.Fatal(err)
			}
			no := false
			if _, err := f.s.PutChannelMember(ctx, "system", ch.ID, f.alice.ID, 0, &no); err != nil {
				t.Fatal(err)
			}
			id := ch.ID
			var wg sync.WaitGroup
			var nameErr, grantErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, nameErr = f.s.PutAgentSettings(ctx, f.ownerA, schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &id})
			}()
			go func() {
				defer wg.Done()
				yes := true
				_, grantErr = f.s.PutChannelMember(ctx, "system", ch.ID, f.alice.ID, 0, &yes)
			}()
			wg.Wait()
			if grantErr != nil {
				t.Fatal(grantErr)
			}
			named, err := f.s.AgentSettings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			isNamed := named.ScopeRequestChannelID != nil && *named.ScopeRequestChannelID == ch.ID
			var lacking *DeciderLacksManageMembersError
			switch {
			case nameErr == nil && !isNamed, nameErr != nil && isNamed:
				t.Fatalf("naming answered %v but the setting is %+v", nameErr, named)
			case nameErr != nil && !errors.As(nameErr, &lacking):
				t.Fatalf("naming = %v", nameErr)
			}
			// Whichever won, alice decides nothing: her can_decide either
			// refused the naming, or came after it and the gate asks
			// manage_members at decision time.
			if isNamed {
				approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
				if err := f.decide(t, approval, f.alice.ID, AgentScopeApproveOption); !errors.Is(err, ErrDecisionNeedsPermission) {
					t.Fatalf("alice decides = %v, want ErrDecisionNeedsPermission", err)
				}
			}
		}
	})
}

// TestAgentScopeOwnerActingWithAnothersCredential: an owner's widening
// applies directly only as the owner's own act (ADR-010: an act made with a
// credential someone else issued is the issuer's too, which SetRole's
// KeepExistingCredentials can leave behind). Made with a credential a
// non-owner issued, or one that is not the owner's, it is held; with one
// another owner issued, it applies. A held one raises a request whose
// issuer, a party, may not decide it.
func TestAgentScopeOwnerActingWithAnothersCredential(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// cred returns the credential the owner acts with.
		cred func(t *testing.T, f *scopeFixture) int64
		held bool
	}{
		{"the owner's own credential", func(t *testing.T, f *scopeFixture) int64 { return f.credOf(t, f.owner.ID, 0) }, false},
		{"issued by an operator who is no owner", func(t *testing.T, f *scopeFixture) int64 { return f.credOf(t, f.owner.ID, f.op.ID) }, true},
		{"issued by another owner", func(t *testing.T, f *scopeFixture) int64 { return f.credOf(t, f.owner.ID, f.owner2.ID) }, false},
		{"a credential that is not the owner's", func(t *testing.T, f *scopeFixture) int64 { return f.credOf(t, f.op2.ID, 0) }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			acting := WithActingCredential(ctx, tt.cred(t, f))
			_, _, err := f.s.PutAgentManifest(acting, f.ownerA, f.agent.ID, grantReq(rw(f.c.ID)))
			_, stored := f.manifestOf(t)
			switch {
			case tt.held && !errors.Is(err, ErrAgentScopeRequestNeeded):
				t.Fatalf("err = %v, want held", err)
			case tt.held && stored:
				t.Fatal("the held write was stored")
			case !tt.held && (err != nil || !stored):
				t.Fatalf("err = %v, stored %v; want applied directly", err, stored)
			}
			rows := auditRowsOf(t, f.s, schema.AuditActionAgentScopeApplied)
			if direct := len(rows) == 1 && rows[0].Detail == "direct=owner"; direct == tt.held {
				t.Errorf("agent_scope_applied rows = %+v, want direct=owner %v", rows, !tt.held)
			}
		})
	}
	t.Run("the issuer may not decide the request", func(t *testing.T) {
		f := newScopeFixture(t)
		acting := WithActingCredential(ctx, f.credOf(t, f.owner.ID, f.op2.ID))
		approval, err := f.s.CreateApproval(acting, f.scopeParams(f.owner.ID, grantReq(rw(f.c.ID))))
		if err != nil {
			t.Fatalf("raise: %v", err)
		}
		r := f.requestOf(t, approval.ID)
		if r.RequestedBy != f.owner.ID {
			t.Errorf("request = %+v", r)
		}
		if err := f.decide(t, approval.ID, f.op2.ID, AgentScopeApproveOption); !errors.Is(err, ErrSelfDecision) && !errors.Is(err, ErrActAsDecision) {
			t.Errorf("the issuer decides = %v, want refused", err)
		}
	})
}

// credOf makes a credential for id, recorded as issued by issuer (0: by
// the host, so id's own).
func (f *scopeFixture) credOf(t *testing.T, id, issuer int64) int64 {
	t.Helper()
	cred, _, err := f.s.CreateCredential(context.Background(), "system", id, "acting", nil)
	if err != nil {
		t.Fatal(err)
	}
	if issuer != 0 {
		if _, err := f.s.db.Exec("UPDATE credentials SET issued_by = ? WHERE id = ?", issuer, cred.ID); err != nil {
			t.Fatal(err)
		}
	}
	return cred.ID
}

// TestAgentScopeApplyNeedsManageMembers: the apply asks manage_members of
// everyone, the requester included (security review of #3151): without it
// the requester is refused the permission and anyone else is told the
// request does not exist; nothing is written.
func TestAgentScopeApplyNeedsManageMembers(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
	if err := f.decide(t, approval, f.op2.ID, AgentScopeApproveOption); err != nil {
		t.Fatal(err)
	}
	req := f.requestOf(t, approval)
	doc, err := f.s.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PutPermissions(ctx, f.ownerA, f.owner.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: []schema.PermissionChangeV1{
		{Permission: schema.PermActAsMembers, Role: schema.PermissionRoleOperator, Granted: false},
		{Permission: schema.PermManageMembers, Role: schema.PermissionRoleOperator, Granted: false},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var denied *PermissionError
	if _, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op.ID), f.op.ID, req.ID); !errors.As(err, &denied) || denied.Permission != schema.PermManageMembers {
		t.Errorf("the requester's apply = %v, want PermissionError naming manage_members", err)
	}
	if _, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op2.ID), f.op2.ID, req.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another operator's apply = %v, want ErrNotFound", err)
	}
	if _, stored := f.manifestOf(t); stored {
		t.Error("a refused apply wrote the manifest")
	}
	if got := f.requestOf(t, approval); got.State != schema.AgentScopeRequestApproved {
		t.Errorf("state = %s, want still approved", got.State)
	}
}
