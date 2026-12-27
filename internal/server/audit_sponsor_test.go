package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/avatar/avatartest"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Dual-identity audit (Permissions V2 B5e, issue #3149): every audit row of
// an agent's act names the agent as actor and its sponsor at the moment of
// the act; a person's row names none.

// sponsoredAgent is a door fixture whose agent is sponsored by an operator,
// "sponsor-op", rather than by root, so a row naming the sponsor cannot be
// mistaken for one naming the deciding owner. The agent may post, attach,
// request, await and check approvals, run, and use the admin door with
// manage_members, in the approval channel it is seated in.
func sponsoredAgent(t *testing.T) (*doorFixture, store.Principal) {
	t.Helper()
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermManageMembers)
	sponsor, _ := newOperator(t, d.authFixture)
	// The sponsor is an ordinary member of the approval channel, so the
	// agent's grants there are within its ceiling (issue #3150).
	seatOrdinary(t, d.srv, d.approvalCh.ID, sponsor.ID)
	if _, err := d.srv.store.SetAgentSponsor(ctx, "system", 0, d.agent.ID, sponsor.ID); err != nil {
		t.Fatal(err)
	}
	d.agentTok = newAgentToken(t, d.srv, d.agent.ID)
	req := adminManifest(d, []schema.Capability{
		schema.CapabilityMessagesPost, schema.CapabilityApprovalsRequest, schema.CapabilityApprovalsAwait,
		schema.CapabilityApprovalsCheck, schema.CapabilitySessionsManage, schema.CapabilityRunsManage,
		schema.CapabilityFilesUpload,
	}, nil, schema.PermManageMembers)
	req.Channels[0].Permissions = append(req.Channels[0].Permissions, schema.ChannelPermissionAttach)
	d.putManifest(t, req)
	d.joinApprovalChannel(t)
	return d, sponsor
}

// exportAudit reads GET /v1/audit as root and returns every line, each
// valid.
func exportAudit(t *testing.T, d *doorFixture) []schema.AuditEventV1 {
	t.Helper()
	rec := d.do(t, "GET", "/v1/audit", d.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/audit = %d %s", rec.Code, rec.Body)
	}
	var out []schema.AuditEventV1
	sc := bufio.NewScanner(rec.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var e schema.AuditEventV1
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("export line %s: %v", sc.Bytes(), err)
		}
		if err := e.Validate(); err != nil {
			t.Fatalf("export line %s: %v", sc.Bytes(), err)
		}
		out = append(out, e)
	}
	return out
}

// TestAgentApprovalAuditNamesSponsorFullChain is the CLAUDE.md rule 3 chain
// for dual-identity audit: an agent calls request_approval over MCP, ntfy is
// notified, an owner decides, the agent's await_decision returns, and the
// trail read through GET /v1/audit names the sponsor on every row the agent
// is the actor of, and on no other. Between the request and the decision an
// owner reassigns the sponsor: the request row keeps the first sponsor, and
// the agent's rows after the move carry the second.
func TestAgentApprovalAuditNamesSponsorFullChain(t *testing.T) {
	ctx := context.Background()
	d, first := sponsoredAgent(t)
	second, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "second-sponsor")
	if err != nil {
		t.Fatal(err)
	}
	promote(t, d.authFixture, second)
	seatOrdinary(t, d.srv, d.approvalCh.ID, second.ID)

	// Request, over MCP, and notify.
	requested := mcpTool(t, d.srv, d.agentTok, "request_approval", approvalMCPArguments(d.approvalCh.ID, time.Now().Add(time.Hour)))
	if requested.code != "ok" {
		t.Fatalf("request_approval = %s", requested.code)
	}
	var created schema.RequestApprovalOutput
	if err := json.Unmarshal(requested.out, &created); err != nil || created.ID == 0 {
		t.Fatalf("request_approval answered %s (%v)", requested.out, err)
	}
	d.waitNtfy(t, 1, "approval request")

	// The sponsor moves, through the owner's route.
	if rec := d.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/sponsor", d.agent.ID), d.rootTok,
		fmt.Sprintf(`{"sponsor_id":%d}`, second.ID)); rec.Code != http.StatusOK {
		t.Fatalf("reassign the sponsor = %d %s", rec.Code, rec.Body)
	}
	// The move ended the agent's credential (issue #3416): it goes on with
	// the one it is given next.
	d.agentTok = newAgentToken(t, d.srv, d.agent.ID)

	// The agent awaits; the owner decides; ntfy hears the resolution.
	awaited := make(chan mcpToolResult, 1)
	go func() {
		awaited <- mcpTool(t, d.srv, d.agentTok, "await_decision", map[string]any{"approval_id": created.ID, "timeout_ms": 5000})
	}()
	d.decide(t, created.ID, "approve")
	d.waitNtfy(t, 2, "approval resolution")
	res := <-awaited
	var out schema.AwaitDecisionOutput
	if res.code != "ok" || json.Unmarshal(res.out, &out) != nil || out.State != schema.ApprovalStateResolved || out.Resolution == nil {
		t.Fatalf("await_decision = %s %s, want resolved", res.code, res.out)
	}
	// The agent acts on the decision: its row is written under the new
	// sponsor.
	if posted := mcpTool(t, d.srv, d.agentTok, "post_message", map[string]any{"channel": d.approvalCh.Name, "body": "approved; placing it"}); posted.code != "ok" {
		t.Fatalf("post_message = %s", posted.code)
	}

	agentA, rootA := auditPrincipal(d.agent.ID), auditPrincipal(d.root.ID)
	firstA, secondA := auditPrincipal(first.ID), auditPrincipal(second.ID)
	approval := fmt.Sprintf("approval:%d", created.ID)
	var chain []string
	started := false
	for _, e := range exportAudit(t, d) {
		started = started || (e.Subject == approval && e.Action == store.AuditApprovalCreated)
		if !started {
			continue
		}
		// The rule on every row from the request on, in the chain or not.
		if e.Actor == agentA && e.Sponsor == "" {
			t.Errorf("row %d %s by the agent names no sponsor", e.ID, e.Action)
		}
		if e.Actor != agentA && e.Sponsor != "" {
			t.Errorf("row %d %s by %s names sponsor %s: only an agent's row has one", e.ID, e.Action, e.Actor, e.Sponsor)
		}
		switch {
		case e.Subject == approval:
			chain = append(chain, e.Action+" "+e.Actor+" sponsor="+e.Sponsor)
		case e.Subject == agentA && e.Action == schema.AuditActionAgentSponsorReassigned:
			chain = append(chain, e.Action+" "+e.Actor+" sponsor="+e.Sponsor)
		case e.Actor == agentA && e.Action == "message.post":
			chain = append(chain, e.Action+" "+e.Actor+" sponsor="+e.Sponsor)
		}
	}
	want := []string{
		store.AuditApprovalCreated + " " + agentA + " sponsor=" + firstA,
		approvals.AuditNotifySent + " system sponsor=",
		schema.AuditActionAgentSponsorReassigned + " " + rootA + " sponsor=",
		store.AuditDecisionCast + " " + rootA + " sponsor=",
		store.AuditApprovalResolved + " system sponsor=",
		approvals.AuditNotifySent + " system sponsor=",
		"message.post " + agentA + " sponsor=" + secondA,
	}
	if strings.Join(chain, "|") != strings.Join(want, "|") {
		t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
	}
}

// TestAgentActsAuditNamesSponsor is the table over the surfaces an agent
// acts through: each act writes at least the row named, and every row the
// act writes with the agent as actor names its sponsor; a person's act names
// none.
func TestAgentActsAuditNamesSponsor(t *testing.T) {
	for _, tt := range []struct {
		name   string
		person bool
		// act does the act and returns the audit action it must write.
		act func(t *testing.T, d *doorFixture) string
	}{
		{"post over MCP", false, func(t *testing.T, d *doorFixture) string {
			mustMCP(t, d, "post_message", map[string]any{"channel": d.approvalCh.Name, "body": "hello"})
			return "message.post"
		}},
		{"post over REST", false, func(t *testing.T, d *doorFixture) string {
			rec := d.do(t, "POST", "/v1/channels/"+d.approvalCh.Name+"/messages", d.agentTok, `{"body":"hello"}`)
			if rec.Code != http.StatusCreated {
				t.Fatalf("post = %d %s", rec.Code, rec.Body)
			}
			return "message.post"
		}},
		{"approval request over MCP", false, func(t *testing.T, d *doorFixture) string {
			mustMCP(t, d, "request_approval", approvalMCPArguments(d.approvalCh.ID, time.Now().Add(time.Hour)))
			return store.AuditApprovalCreated
		}},
		{"admin-door action", false, func(t *testing.T, d *doorFixture) string {
			d.submitGated(t, submitBody(schema.AdminActionDisableMember, principalTarget(d.alice.ID), "", "alice asked to leave"))
			return store.AuditAdminActionRequested
		}},
		{"run", false, func(t *testing.T, d *doorFixture) string {
			var sess schema.SessionV1
			decodeMCP(t, mustMCP(t, d, "register_session", map[string]any{"client": "adapter"}), &sess)
			mustMCP(t, d, "start_run", map[string]any{"session_id": sess.ID, "channel": d.approvalCh.Name, "task": "t"})
			return store.AuditRunStarted
		}},
		{"reaction", false, func(t *testing.T, d *doorFixture) string {
			msg := d.postAs(t, d.rootTok, d.approvalCh.Name, "react to me")
			mustMCP(t, d, "set_reaction", map[string]any{"channel": d.approvalCh.Name, "message_id": msg, "emoji": "👍"})
			return store.AuditReactionSet
		}},
		{"upload", false, func(t *testing.T, d *doorFixture) string {
			d.srv.cfg.MaxUploadBytes = testUploadLimit
			if d.srv.cfg.DataDir == "" {
				d.srv.cfg.DataDir = t.TempDir()
			}
			d.srv.setAgentUploadsPerHour(DefaultAgentUploadsPerHour)
			req := httptest.NewRequest(http.MethodPost, "/v2/channels/"+d.approvalCh.Name+"/files?filename=a.png", bytes.NewReader(avatartest.PNG(t, avatartest.Fill(2, 2, func(int, int) color.NRGBA { return color.NRGBA{A: 255} }))))
			req.Header.Set("Authorization", "Bearer "+d.agentTok)
			req.Header.Set("Content-Type", "image/png")
			rec := httptest.NewRecorder()
			d.srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated {
				t.Fatalf("upload = %d %s", rec.Code, rec.Body)
			}
			return store.AuditFileUploaded
		}},
		{"denial", false, func(t *testing.T, d *doorFixture) string {
			// "general" is not in the agent's grants.
			if res := mcpTool(t, d.srv, d.agentTok, "post_message", map[string]any{"channel": "general", "body": "x"}); res.code == "ok" {
				t.Fatal("a post outside the agent's grants was let through")
			}
			return "access_denied"
		}},
		{"a person's post", true, func(t *testing.T, d *doorFixture) string {
			d.postAs(t, d.aliceTok, "general", "hello")
			return "message.post"
		}},
		{"a person's decision", true, func(t *testing.T, d *doorFixture) string {
			var created schema.RequestApprovalOutput
			decodeMCP(t, mustMCP(t, d, "request_approval", approvalMCPArguments(d.approvalCh.ID, time.Now().Add(time.Hour))), &created)
			d.decide(t, created.ID, "approve")
			return store.AuditDecisionCast
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			d, sponsor := sponsoredAgent(t)
			before, err := d.srv.store.LastAuditID(ctx)
			if err != nil {
				t.Fatal(err)
			}
			action := tt.act(t, d)
			events, err := d.srv.store.ListAuditEvents(ctx, before, 1000)
			if err != nil {
				t.Fatal(err)
			}
			agentA, sponsorA := auditPrincipal(d.agent.ID), auditPrincipal(sponsor.ID)
			var found bool
			for _, e := range events {
				switch {
				case e.Actor == agentA && e.Sponsor != sponsorA:
					t.Errorf("row %d %s by the agent names sponsor %q, want %q", e.ID, e.Action, e.Sponsor, sponsorA)
				case e.Actor != agentA && e.Sponsor != "":
					t.Errorf("row %d %s by %s names sponsor %q, want none", e.ID, e.Action, e.Actor, e.Sponsor)
				}
				if e.Action != action {
					continue
				}
				if tt.person {
					found = found || strings.HasPrefix(e.Actor, "principal:") && e.Actor != agentA
				} else {
					found = found || e.Actor == agentA
				}
			}
			if !found {
				t.Errorf("no %s row by the expected actor among %+v", action, events)
			}
		})
	}
}

func mustMCP(t *testing.T, d *doorFixture, name string, args map[string]any) json.RawMessage {
	t.Helper()
	res := mcpTool(t, d.srv, d.agentTok, name, args)
	if res.code != "ok" {
		t.Fatalf("%s = %s", name, res.code)
	}
	return res.out
}

func decodeMCP(t *testing.T, doc json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(doc, v); err != nil {
		t.Fatalf("decode %s: %v", doc, err)
	}
}

// TestAuditExportSponsorRoundTrip: GET /v1/audit answers sponsor as the last
// key of an agent's row and omits it from every other, and each line decodes
// and encodes back to the same bytes.
func TestAuditExportSponsorRoundTrip(t *testing.T) {
	d, sponsor := sponsoredAgent(t)
	mustMCP(t, d, "post_message", map[string]any{"channel": d.approvalCh.Name, "body": "hello"})
	d.postAs(t, d.aliceTok, "general", "hello")
	rec := d.do(t, "GET", "/v1/audit", d.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/audit = %d %s", rec.Code, rec.Body)
	}
	agentA := auditPrincipal(d.agent.ID)
	var with, without int
	for _, line := range bytes.Split(bytes.TrimSuffix(rec.Body.Bytes(), []byte("\n")), []byte("\n")) {
		var e schema.AuditEventV1
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatalf("line %s: %v", line, err)
		}
		again, err := json.Marshal(e)
		if err != nil || !bytes.Equal(again, line) {
			t.Errorf("line %s re-encodes as %s (%v)", line, again, err)
		}
		hasKey := bytes.Contains(line, []byte(`"sponsor"`))
		switch {
		case e.Actor == agentA:
			with++
			if suffix := fmt.Sprintf(`,"sponsor":%q}`, auditPrincipal(sponsor.ID)); !bytes.HasSuffix(line, []byte(suffix)) {
				t.Errorf("the agent's line %s does not end with %s", line, suffix)
			}
		case hasKey:
			t.Errorf("line %s by %s carries a sponsor key", line, e.Actor)
		default:
			without++
		}
	}
	if with == 0 || without == 0 {
		t.Errorf("lines with a sponsor %d, without %d: want some of each", with, without)
	}
}
