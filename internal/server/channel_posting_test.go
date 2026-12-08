package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func TestChannelPostingREST(t *testing.T) {
	ctx := context.Background()
	f := newAgentUploadFixture(t)
	f.grant(t, "aria", schema.ChannelPermissionPostNet, schema.ChannelPermissionWhisper)
	f.manifest(t, "arlo", nil, schema.ChannelPermissionRead, schema.ChannelPermissionWhisper, schema.ChannelPermissionAttach)
	if _, err := f.srv.store.SetChannelMemberManages(ctx, "system", f.ops.ID, f.p("ann").ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.SetRole(ctx, "system", f.root.ID, f.p("nina").ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	public := schema.ChannelPublic
	if _, err := f.srv.store.ChannelSettings(ctx, "system", 0, f.ops.ID, store.ChannelSettingsChange{Visibility: &public}, time.Now()); err != nil {
		t.Fatal(err)
	}
	guest := newGuest(t, f.srv, "Visitor", time.Hour, 2*time.Hour, f.ops.ID)
	root := f.mustPost(t, "ann", `{"body":"root"}`)
	netRoot := f.mustPost(t, "ann", `{"body":"net root",`+netAudience(f.net1.ID)+`}`)
	memberPost := f.mustPost(t, "wes", `{"body":"member post"}`)
	operatorPost := f.mustPost(t, "nina", `{"body":"operator post"}`)
	pending := f.mustUpload(t, "wes", "pending.txt", []byte("pending"))
	mgrPending := f.mustUpload(t, "ann", "manager.txt", []byte("manager"))

	const hookToken = "announcement-hook-token"
	if _, err := f.srv.store.CreateHook(ctx, "system", hookToken, f.ops.ID, f.p("ann").ID); err != nil {
		t.Fatal(err)
	}
	const agentHookToken = "announcement-agent-hook-token"
	if _, err := f.srv.store.CreateHook(ctx, "system", agentHookToken, f.ops.ID, f.p("aria").ID); err != nil {
		t.Fatal(err)
	}
	agentHookPath := "/v1/hooks/" + agentHookToken
	if rec := f.authFixture.do(t, "POST", agentHookPath, "", `{"body":"from agent hook"}`); rec.Code != http.StatusCreated {
		t.Fatalf("agent hook in everyone mode = %d %s", rec.Code, rec.Body)
	}
	settingsPath := fmt.Sprintf("/v1/channels/%d/settings", f.ops.ID)
	rec := f.authFixture.do(t, "PUT", settingsPath, f.rootTok, `{"posting":"managers"}`)
	if rec.Code != http.StatusOK || decodeBody[schema.ChannelSettingsResponseV1](t, rec).Channel.Posting != schema.ChannelPostingManagers {
		t.Fatalf("settings = %d %s", rec.Code, rec.Body)
	}
	restricted := &restrictedFixture{authFixture: f.authFixture}
	restricted.withhold(t, schema.PermManageChannels)
	assertErrorBody(t, f.authFixture.do(t, "PUT", settingsPath, f.p("nina").token, `{"posting":"everyone"}`), 403, schema.ErrorCodePermissionDenied)
	assertErrorBody(t, f.authFixture.do(t, "PUT", settingsPath, f.p("ann").token, `{"posting":"everyone"}`), 403, "forbidden")

	postPath := "/v2/channels/ops/messages"
	reply := func(id int64) string { return fmt.Sprintf(`{"body":"reply","thread_root_id":%d}`, id) }
	whisper := `{"body":"whisper",` + whisperAudience(f.p("olga").ID) + `}`
	net := `{"body":"net",` + netAudience(f.net1.ID) + `}`
	announcement := schema.ErrorCodeChannelAnnouncementOnly
	tests := []struct {
		name, who, method, path, body string
		status                        int
		code                          string
	}{
		{"v0 member", "wes", "POST", "/v0/channels/ops/messages", `{"body":"v0"}`, 403, announcement},
		{"v1 member", "wes", "POST", "/v1/channels/ops/messages", `{"body":"v1"}`, 403, announcement},
		{"v2 member", "wes", "POST", postPath, `{"body":"v2"}`, 403, announcement},
		{"guest", "guest", "POST", postPath, `{"body":"v2"}`, 403, announcement},
		{"v0 manager", "ann", "POST", "/v0/channels/ops/messages", `{"body":"v0"}`, 201, ""},
		{"v1 manager", "ann", "POST", "/v1/channels/ops/messages", `{"body":"v1"}`, 201, ""},
		{"joined restricted operator", "nina", "POST", postPath, `{"body":"v2"}`, 201, ""},
		{"agent with post", "aria", "POST", postPath, `{"body":"agent"}`, 201, ""},
		{"agent without post", "arlo", "POST", postPath, `{"body":"agent"}`, 403, "forbidden"},
		{"member whisper", "wes", "POST", postPath, whisper, 403, announcement},
		{"agent whisper with post", "aria", "POST", postPath, whisper, 201, ""},
		{"agent whisper without post", "arlo", "POST", postPath, whisper, 403, announcement},
		{"member net", "dina", "POST", postPath, net, 403, announcement},
		{"operator net", "nina", "POST", postPath, net, 201, ""},
		{"agent net with post", "aria", "POST", postPath, net, 201, ""},
		{"member reply", "wes", "POST", postPath, reply(root), 403, announcement},
		{"member scoped reply", "dina", "POST", postPath, reply(netRoot), 403, announcement},
		{"unseen scoped root", "wes", "POST", postPath, reply(netRoot), 404, "thread_not_found"},
		{"manager reply", "ann", "POST", postPath, reply(root), 201, ""},
		{"operator scoped reply", "nina", "POST", postPath, reply(netRoot), 201, ""},
		{"member edit", "wes", "PUT", epath("ops", memberPost), editBody("edited"), 403, announcement},
		{"edit another author", "wes", "PUT", epath("ops", root), editBody("edited"), 404, "message_not_found"},
		{"manager edit", "ann", "PUT", epath("ops", root), editBody("edited by manager"), 200, ""},
		{"operator edit", "nina", "PUT", epath("ops", operatorPost), editBody("edited by operator"), 200, ""},
		{"pending file", "wes", "POST", postPath, attachBody("pending", "", pending.ID), 403, announcement},
		{"manager pending file", "ann", "POST", postPath, attachBody("pending", "", mgrPending.ID), 201, ""},
		{"member reaction", "wes", "PUT", rpath("ops", root, thumbsUp), "", 200, ""},
		{"remove reaction", "wes", "DELETE", rpath("ops", root, thumbsUp), "", 200, ""},
		{"hook with manager attribution", "", "POST", "/v1/hooks/" + hookToken, `{"body":"from hook"}`, 403, announcement},
		{"hook with agent attribution", "", "POST", agentHookPath, `{"body":"from agent hook"}`, 403, announcement},
		{"invalid hook", "", "POST", "/v1/hooks/unknown", `{"body":"from hook"}`, 404, "hook_not_found"},
		{"nonmember", "nora", "POST", postPath, `{"body":"v2"}`, 404, "channel_not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := f.audit(t)
			beforeDelivery := len(f.rec.messages())
			token := ""
			if tt.who == "guest" {
				token = guest.Token
			} else if tt.who != "" {
				token = f.p(tt.who).token
			}
			rec := f.authFixture.do(t, tt.method, tt.path, token, tt.body)
			if tt.code != "" {
				assertErrorBody(t, rec, tt.status, tt.code)
				if len(f.rec.messages()) != beforeDelivery {
					t.Error("refused write was broadcast")
				}
				for _, a := range f.audit(t)[len(before):] {
					switch a.Action {
					case "message.post", store.AuditFileAttached, store.AuditFileUploaded, store.AuditMessageEdited:
						t.Errorf("refused write emitted %s", a.Action)
					}
				}
			} else if rec.Code != tt.status {
				t.Fatalf("response = %d %s, want %d", rec.Code, rec.Body, tt.status)
			} else if tt.name == "v0 manager" && len(f.rec.messages()) != beforeDelivery+1 {
				t.Error("manager post was not broadcast")
			}
		})
	}
	for _, tt := range []struct {
		who  string
		want int
	}{
		{"wes", 403}, {"ann", 201}, {"nina", 201}, {"aria", 201}, {"arlo", 403},
	} {
		t.Run("upload "+tt.who, func(t *testing.T) {
			out := f.upload(t, tt.who, "image.png", "image/png", testPNG)
			if out.status != tt.want || tt.want == 403 && !strings.Contains(string(out.body), announcement) {
				t.Fatalf("upload = %s, want %d", out, tt.want)
			}
		})
	}
	t.Run("demoted manager", func(t *testing.T) {
		if _, err := f.srv.store.SetChannelMemberManages(ctx, "system", f.ops.ID, f.p("ann").ID, false); err != nil {
			t.Fatal(err)
		}
		assertErrorBody(t, f.authFixture.do(t, "POST", postPath, f.p("ann").token, reply(root)), 403, announcement)
	})
	t.Run("demoted operator", func(t *testing.T) {
		if _, err := f.srv.store.SetRole(ctx, "system", f.root.ID, f.p("nina").ID, store.RoleMember, nil); err != nil {
			t.Fatal(err)
		}
		assertErrorBody(t, f.authFixture.do(t, "POST", postPath, f.p("nina").token, `{"body":"after demotion"}`), 403, announcement)
	})
}

func TestChannelPostingAuthOff(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t)
	channel, _ := createTestChannelAndPrincipal(t, srv)
	author, err := srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "manager")
	if err != nil {
		t.Fatal(err)
	}
	manages := true
	if _, err := srv.store.PutChannelMember(ctx, "system", channel.ID, author.ID, 0, &manages); err != nil {
		t.Fatal(err)
	}
	root, err := srv.store.InsertMessageV1(ctx, channel.ID, author.ID, "root", nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &authFixture{srv: srv}
	path := fmt.Sprintf("/v1/channels/%d/settings", channel.ID)
	postPath := "/v2/channels/" + channel.Name + "/messages"
	body := fmt.Sprintf(`{"author_id":%d,"body":"auth off"}`, author.ID)
	reply := fmt.Sprintf(`{"author_id":%d,"body":"auth off reply","thread_root_id":%d}`, author.ID, root.ID)
	args := approvalMCPArguments(channel.ID, time.Now().Add(time.Hour))
	args["requester_id"] = author.ID
	approval, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		body       string
		mode       schema.ChannelPosting
		postStatus int
	}{
		{`{"posting":"managers"}`, schema.ChannelPostingManagers, http.StatusForbidden},
		{`{"posting":null,"default":false}`, schema.ChannelPostingManagers, http.StatusForbidden},
		{`{"posting":"everyone"}`, schema.ChannelPostingEveryone, http.StatusCreated},
	} {
		rec := f.do(t, http.MethodPut, path, "", step.body)
		if rec.Code != http.StatusOK || decodeBody[schema.ChannelSettingsResponseV1](t, rec).Channel.Posting != step.mode {
			t.Fatalf("auth-off settings %s = %d %s", step.body, rec.Code, rec.Body)
		}
		for _, attempt := range []struct{ url, body string }{
			{postPath, body}, {postPath, reply}, {"/v1/approvals", string(approval)},
		} {
			posted := f.do(t, http.MethodPost, attempt.url, "", attempt.body)
			if step.postStatus == http.StatusForbidden {
				assertErrorBody(t, posted, step.postStatus, schema.ErrorCodeChannelAnnouncementOnly)
			} else if posted.Code != step.postStatus {
				t.Fatalf("auth-off POST to %s = %d %s", attempt.url, posted.Code, posted.Body)
			}
		}
	}
}

func TestChannelPostingIntervention(t *testing.T) {
	f := newInterventionFixture(t)
	run := f.start(t, f.botTok, f.sess, "general", 0, "channel-wide task")
	settings := fmt.Sprintf("/v1/channels/%d/settings", f.general.ID)
	if rec := f.do(t, "PUT", settings, f.rootTok, `{"posting":"managers"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	auditBefore := len(f.audit(t))
	assertErrorBody(t, f.ask(t, f.aliceTok, run.ID, schema.InterventionKindMessage, "please also run the linter"),
		http.StatusForbidden, schema.ErrorCodeChannelAnnouncementOnly)
	list := f.do(t, "GET", runInterventionsPath(run.ID), f.aliceTok, "")
	if list.Code != http.StatusOK || len(validInterventionList(t, list).Interventions) != 0 || len(f.audit(t)) != auditBefore {
		t.Fatalf("refused intervention left a write: list = %d %s", list.Code, list.Body)
	}
	f.mustAsk(t, f.rootTok, run.ID, schema.InterventionKindMessage)
}

func TestChannelPostingWhisperRun(t *testing.T) {
	f := newRunFixture(t)
	session := f.session(t, f.botTok)
	requestPath := sessionPath(session, "/runs")
	request := runBody("general", f.whisper, "answer the whisper")
	setGrants := func(permissions ...schema.ChannelPermission) {
		f.grant(t, f.bot.ID, schema.Capabilities(), nil, map[int64][]schema.ChannelPermission{f.general.ID: permissions})
	}
	setGrants(schema.ChannelPermissionRead, schema.ChannelPermissionWhisper)
	f.start(t, f.botTok, session, "general", f.whisper, "allowed in everyone mode")
	settings := fmt.Sprintf("/v1/channels/%d/settings", f.general.ID)
	if rec := f.do(t, "PUT", settings, f.rootTok, `{"posting":"managers"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	auditBefore := len(f.audit(t))
	assertErrorBody(t, f.do(t, "POST", requestPath, f.botTok, request), http.StatusForbidden, schema.ErrorCodeChannelAnnouncementOnly)
	if len(f.audit(t)) != auditBefore {
		t.Fatal("refused run wrote to the audit log")
	}
	setGrants(schema.ChannelPermissionRead, schema.ChannelPermissionWhisper, schema.ChannelPermissionPost)
	f.start(t, f.botTok, session, "general", f.whisper, "allowed with the post grant")
}

func TestChannelPostingApprovalRequests(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	if _, err := f.srv.store.SetChannelMemberManages(ctx, "system", f.ops.ID, f.p("ann").ID, true); err != nil {
		t.Fatal(err)
	}
	f.manifest(t, "arlo", []schema.Capability{schema.CapabilityApprovalsRequest}, schema.ChannelPermissionPost)
	settings := fmt.Sprintf("/v1/channels/%d/settings", f.ops.ID)
	if rec := f.do(t, "PUT", settings, f.rootTok, `{"posting":"managers"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	args := approvalMCPArguments(f.ops.ID, time.Now().Add(time.Hour))
	body, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	auditBefore := len(f.audit(t))
	assertErrorBody(t, f.do(t, "POST", "/v1/approvals", f.p("wes").token, string(body)), http.StatusForbidden, schema.ErrorCodeChannelAnnouncementOnly)
	if out := mcpTool(t, f.srv, f.p("arlo").token, "request_approval", args); out.code != schema.ErrorCodeChannelAnnouncementOnly {
		t.Fatalf("request_approval without messages.post = %s %s", out.code, out.out)
	}
	if open, err := f.srv.store.ListOpenApprovals(ctx); err != nil || len(open) != 0 || len(f.audit(t)) != auditBefore {
		t.Fatalf("refused approvals left a write: approvals = %v, err = %v", open, err)
	}
	if rec := f.do(t, "POST", "/v1/approvals", f.p("ann").token, string(body)); rec.Code != http.StatusCreated {
		t.Fatalf("manager approval = %d %s", rec.Code, rec.Body)
	}
	if out := mcpTool(t, f.srv, f.p("aria").token, "request_approval", args); out.code != "ok" {
		t.Fatalf("request_approval with messages.post and post grant = %s %s", out.code, out.out)
	}
}

func TestChannelPostingGatedApprovalRequest(t *testing.T) {
	d := newDoorFixture(t, schema.PermManageMembers)
	settings := fmt.Sprintf("/v1/channels/%d/settings", d.approvalCh.ID)
	if rec := d.do(t, "PUT", settings, d.rootTok, `{"posting":"managers"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	body := submitBody(schema.AdminActionDisableMember, principalTarget(d.alice.ID), "", "member requested it")
	assertErrorBody(t, d.do(t, "POST", "/v1/admin/actions", d.agentTok, body), http.StatusForbidden, schema.ErrorCodeChannelAnnouncementOnly)
	if open, err := d.srv.store.ListOpenApprovals(context.Background()); err != nil || len(open) != 0 {
		t.Fatalf("refused admin request left an approval: %v, %v", open, err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.notified) != 0 {
		t.Fatalf("refused admin request notified %v", d.notified)
	}
}

func TestChannelPostingMCP(t *testing.T) {
	f := newAgentUploadFixture(t)
	f.grant(t, "aria", schema.ChannelPermissionWhisper, schema.ChannelPermissionWhisperAgent)
	f.manifest(t, "arlo", nil, schema.ChannelPermissionRead, schema.ChannelPermissionWhisper, schema.ChannelPermissionWhisperAgent, schema.ChannelPermissionAttach)
	olga, aria, arlo := f.p("olga").ID, f.p("aria").ID, f.p("arlo").ID
	root := f.mustPost(t, "ann", `{"body":"root"}`)
	scopedRoot := f.mustPost(t, "ann", `{"body":"root",`+whisperAudience(aria, arlo)+`}`)
	invisibleRoot := f.mustPost(t, "ann", `{"body":"private root",`+whisperAudience(olga)+`}`)
	rec := f.authFixture.do(t, "PUT", fmt.Sprintf("/v1/channels/%d/settings", f.ops.ID), f.rootTok, `{"posting":"managers"}`)
	if rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	image := []map[string]any{attachment("image.png", "image/png", testPNG)}
	for _, tt := range []struct {
		name, who, want string
		audience        map[string]any
		root            int64
		inline          bool
	}{
		{"wide", "aria", "ok", nil, 0, false},
		{"wide without grant", "arlo", "forbidden", nil, 0, false},
		{"inline", "aria", "ok", nil, 0, true},
		{"inline without grant", "arlo", "forbidden", nil, 0, true},
		{"whisper inline", "aria", "ok", mcpWhisper(olga), 0, true},
		{"whisper inline without grant", "arlo", schema.ErrorCodeChannelAnnouncementOnly, mcpWhisper(olga), 0, true},
		{"wide reply inline", "aria", "ok", nil, root, true},
		{"scoped reply inline", "aria", "ok", nil, scopedRoot, true},
		{"scoped reply without grant", "arlo", schema.ErrorCodeChannelAnnouncementOnly, nil, scopedRoot, true},
		{"reply to invisible root", "arlo", "thread_not_found", nil, invisibleRoot, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			before, err := f.srv.store.CountFiles(ctx)
			if err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"channel": "ops", "body": "test"}
			if tt.inline {
				args["attachments"] = image
			}
			if tt.audience != nil {
				args["audience"] = tt.audience
			}
			if tt.root != 0 {
				args["thread_root_id"] = tt.root
			}
			out := f.mcpCall(t, f.p(tt.who).token, "post_message", args)
			if out.result() != tt.want {
				t.Fatalf("MCP result = %s, want %s", out.body, tt.want)
			}
			if tt.want == schema.ErrorCodeChannelAnnouncementOnly {
				var wire struct {
					Result struct {
						StructuredContent schema.Error `json:"structuredContent"`
					} `json:"result"`
				}
				if err := json.Unmarshal([]byte(out.body), &wire); err != nil || wire.Result.StructuredContent.Code != tt.want {
					t.Fatalf("structured refusal = %s, %v", out.body, err)
				}
			}
			after, err := f.srv.store.CountFiles(ctx)
			delta := 0
			if tt.inline && tt.want == "ok" {
				delta = 1
			}
			if err != nil || after != before+delta {
				t.Fatalf("file rows %d -> %d, %v; want delta %d", before, after, err, delta)
			}
		})
	}
	out := f.mcpCall(t, f.p("aria").token, "read_channel", map[string]any{"channel": "ops"})
	var response struct {
		Result struct {
			StructuredContent struct {
				Posting schema.ChannelPosting `json:"posting"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out.body), &response); err != nil || response.Result.StructuredContent.Posting != schema.ChannelPostingManagers {
		t.Fatalf("read_channel posting: %v, %s", err, out.body)
	}
}

func TestChannelPostingLiveSettings(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	base := wsTestServer(t, f.srv)
	c := dialEvents(t, base, "/v1/events/ws?channel=ops", f.tokens["ann"])
	if first := c.next(); first.schema != schema.SessionRosterSchemaV1 {
		t.Fatalf("first frame = %v, want roster", first)
	}
	path := fmt.Sprintf("/v1/channels/%d/settings", f.ops.ID)
	for _, mode := range []schema.ChannelPosting{schema.ChannelPostingManagers, schema.ChannelPostingEveryone} {
		body, err := json.Marshal(schema.ChannelSettingsRequestV1{Posting: &mode})
		if err != nil {
			t.Fatal(err)
		}
		rec := f.do(t, "PUT", path, f.rootTok, string(body))
		if rec.Code != 200 || decodeBody[schema.ChannelSettingsResponseV1](t, rec).Channel.Posting != mode {
			t.Fatalf("update = %d %s, want %q", rec.Code, rec.Body, mode)
		}
		if fr := c.next(); fr.schema != schema.ChannelSchemaV1 || fr.channel.Posting != mode {
			t.Fatalf("update frame = %v, want %q", fr, mode)
		}
	}
}

func TestChannelPostingAdminApproval(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermManageChannels)
	ch, err := d.srv.store.CreateChannel(ctx, "progress")
	if err != nil {
		t.Fatal(err)
	}
	target := &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: ch.ID}
	path := fmt.Sprintf("/v1/channels/%d/settings", ch.ID)
	assertErrorBody(t, d.do(t, "PUT", path, d.agentTok, `{"posting":"managers"}`), 403, "forbidden")
	for _, params := range []string{`{}`, `{"posting":null}`, `{"posting":"guests"}`, `{"posting":"managers","default":null}`} {
		assertErrorBody(t, d.do(t, "POST", "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionSetChannelPosting, target, params, "")), 400, "invalid_request")
	}
	mode := func() schema.ChannelPosting {
		t.Helper()
		got, err := d.srv.store.ChannelByID(ctx, ch.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Posting
	}
	for _, tt := range []struct {
		mode     schema.ChannelPosting
		decision string
	}{
		{schema.ChannelPostingManagers, "run"},
		{schema.ChannelPostingEveryone, "refuse"},
		{schema.ChannelPostingEveryone, "run"},
	} {
		old := mode()
		id := d.submitGated(t, submitBody(schema.AdminActionSetChannelPosting, target, fmt.Sprintf(`{"posting":%q}`, tt.mode), "progress"))
		if got := mode(); got != old {
			t.Fatalf("pending approval changed mode: %s -> %s", old, got)
		}
		d.decide(t, id, tt.decision)
		rec := d.run(t, id, d.agentTok)
		if tt.decision == "refuse" {
			assertErrorBody(t, rec, 409, schema.ErrorCodeApprovalNotApproved)
			if mode() != old {
				t.Fatal("rejected approval changed mode")
			}
			continue
		}
		if rec.Code != 200 || mode() != tt.mode {
			t.Fatalf("run = %d %s, mode %q", rec.Code, rec.Body, mode())
		}
		assertErrorBody(t, d.run(t, id, d.agentTok), 409, schema.ErrorCodeApprovalAlreadyRun)
	}
}
