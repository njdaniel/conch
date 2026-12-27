package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Who can, and why (Permissions V2 B7a-2, issue #3251). The world is
// newAdminFixture's (root and own2 owners, op2 an operator, mgr a manager of
// general, cand a member, alice a member, bot an agent with read and post in
// general and no catalog grant), with:
//
//   - alice braked: voice and inviting switched off;
//   - news, a channel only its managers post in, with cand and mgr (its
//     manager) in it;
//   - admin, an agent sponsored by root with manage_channels and
//     read_audit_log and read and post in general;
//   - over, an agent sponsored by op2, an operator in general but not in
//     lobby, granted read and post in both and change_server_settings,
//     which operators do not hold here: its lobby grant and its catalog
//     grant are over the ceiling.
type whyWorld struct {
	*adminFixture
	news            store.Channel
	admin, over     store.Principal
	adminTok, overT string
}

func newWhyWorld(t *testing.T) *whyWorld {
	t.Helper()
	ctx := context.Background()
	w := &whyWorld{adminFixture: newAdminFixture(t)}
	st := w.srv.store
	rootActor := fmt.Sprintf("principal:%d", w.root.ID)
	if _, err := st.SetVoiceAllowed(ctx, rootActor, w.root.ID, w.alice.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetMayInvite(ctx, rootActor, w.alice.ID, false); err != nil {
		t.Fatal(err)
	}
	var err error
	if w.news, err = st.CreateChannel(ctx, "news"); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	if _, err := st.PutChannelMember(ctx, "system", w.news.ID, w.mgr.ID, 0, &no, &yes); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddChannelMember(ctx, "system", w.news.ID, w.cand.ID, 0); err != nil {
		t.Fatal(err)
	}
	if rec := w.do(t, "PUT", fmt.Sprintf("/v1/channels/%d/settings", w.news.ID), w.rootTok, `{"posting":"managers"}`); rec.Code != http.StatusOK {
		t.Fatalf("news settings = %d %s", rec.Code, rec.Body)
	}
	// Operators lose change_server_settings, so op2's ceiling lacks it.
	doc, err := st.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutPermissions(ctx, rootActor, w.root.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision,
		Changes: []schema.PermissionChangeV1{{Permission: schema.PermChangeServerSettings, Role: schema.PermissionRoleOperator, Granted: false}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	seatOrdinary(t, w.srv, w.general.ID, w.op2.ID)
	// The AI administrators' approval channel, root its one decider.
	approvals, err := st.CreateChannel(ctx, "why-approvals")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutChannelMember(ctx, "system", approvals.ID, w.root.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}

	agent := func(name string, perms []schema.Permission, channels ...int64) (store.Principal, string) {
		t.Helper()
		p, err := st.CreatePrincipal(ctx, store.PrincipalAgent, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := st.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		req := schema.PutAgentManifestRequestV1{DisplayName: name, Tier: schema.AgentTierA,
			Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost}, Permissions: perms}
		for _, ch := range channels {
			if _, err := st.AddChannelMember(ctx, "system", ch, p.ID, 0); err != nil {
				t.Fatal(err)
			}
			req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: ch,
				Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}})
		}
		if len(perms) > 0 {
			req.Capabilities = append(req.Capabilities, schema.CapabilityAdminAct)
			req.Admin = &schema.AgentAdminV1{ApprovalChannelID: approvals.ID}
		}
		if _, _, err := st.PutAgentManifest(ctx, "system", p.ID, req); err != nil {
			t.Fatalf("manifest of %s: %v", name, err)
		}
		ensureTestSponsor(t, w.srv, p.ID)
		return p, tok
	}
	w.admin, w.adminTok = agent("why-admin", []schema.Permission{schema.PermManageChannels, schema.PermReadAuditLog}, w.general.ID, approvals.ID)
	w.over, w.overT = agent("why-over", []schema.Permission{schema.PermChangeServerSettings}, w.general.ID, w.lobby.ID, approvals.ID)
	if _, err := st.SetAgentSponsor(ctx, rootActor, w.root.ID, w.over.ID, w.op2.ID); err != nil {
		t.Fatalf("sponsor over: %v", err)
	}
	w.overT = newAgentToken(t, w.srv, w.over.ID)
	if w.alice, err = st.PrincipalByID(ctx, w.alice.ID); err != nil {
		t.Fatal(err)
	}
	return w
}

// why asks the route as token, with the query q.
func (w *whyWorld) why(t *testing.T, token string, q url.Values) (*whyResult, schema.PermissionWhyResponseV1) {
	t.Helper()
	rec := w.do(t, "GET", "/v1/permissions/why?"+q.Encode(), token, "")
	res := &whyResult{code: rec.Code, body: rec.Body.String()}
	var resp schema.PermissionWhyResponseV1
	if rec.Code == http.StatusOK {
		resp = decodeBody[schema.PermissionWhyResponseV1](t, rec)
		if err := resp.Validate(); err != nil {
			t.Fatalf("invalid answer %s: %v", rec.Body, err)
		}
	}
	return res, resp
}

type whyResult struct {
	code int
	body string
}

// realDecision is what the action's own route decides for p, asked as p
// where the route is a request (reading and posting, the voice presence
// every voice route begins with, the channel-manager class), and by the
// function the route asks where it is not: can (permittedTx) for a catalog
// permission, under the admin door's mark for an agent, whose catalog grant
// is authority only there; the share and camera permissions on top of the
// voice gate; and the decide right, which agents never hold (their approval
// routes are refused).
func (w *whyWorld) realDecision(t *testing.T, p store.Principal, token string, action schema.PermissionWhyAction, ch store.Channel) bool {
	t.Helper()
	ctx := context.Background()
	agent := p.Kind == store.PrincipalAgent
	permitted := func(perm schema.Permission) bool {
		t.Helper()
		c := ctx
		if agent {
			c = store.WithAdminDispatch(ctx)
		}
		ok, err := w.srv.store.Permitted(c, p.ID, perm)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	ok2xx := func(method, path, body string) bool {
		t.Helper()
		rec := w.do(t, method, path, token, body)
		return rec.Code >= 200 && rec.Code < 300
	}
	if !action.ChannelAct() {
		return permitted(schema.Permission(action))
	}
	name := url.PathEscape(ch.Name)
	voice := func() bool { return ok2xx("GET", "/v1/channels/"+name+"/voice", "") }
	switch action {
	case schema.PermissionWhyRead:
		return ok2xx("GET", "/v1/channels/"+name+"/messages", "")
	case schema.PermissionWhyPost:
		return ok2xx("POST", "/v1/channels/"+name+"/messages", `{"body":"why"}`)
	case schema.PermissionWhyJoinVoice, schema.PermissionWhyTalk:
		return voice()
	case schema.PermissionWhyShareScreenIn:
		return voice() && permitted(schema.PermShareScreen)
	case schema.PermissionWhyUseCameraIn:
		return voice() && permitted(schema.PermUseCamera)
	case schema.PermissionWhyManageChannel:
		if agent {
			return permitted(schema.PermManageChannels)
		}
		return ok2xx("GET", "/v1/channels/"+name+"/bans", "")
	case schema.PermissionWhyDecideApprovals:
		if agent {
			return false
		}
		can, err := w.srv.store.CanDecideApprovals(ctx, ch.ID, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return can
	}
	t.Fatalf("no real decision for %q", action)
	return false
}

// TestPermissionWhyAgreesWithTheDecision is the core test: for every action
// and every kind of principal, allowed is what the action's route decides.
// A mismatch is a bug in the explanation, never in the decision. Every link
// kind but room_owner_standing (B3) appears somewhere.
//
// This test is the real guarantee that an explanation matches the route:
// the store's errWhyDisagrees only checks a chain against its own answer.
// Every new action in PermissionWhyAction must get a case in realDecision
// (which fails on an action it does not know), asked through the route
// that decides it.
func TestPermissionWhyAgreesWithTheDecision(t *testing.T) {
	w := newWhyWorld(t)
	type who struct {
		name  string
		p     store.Principal
		token string
	}
	principals := []who{
		{"owner", w.root, w.rootTok},
		{"operator", w.op2, w.op2Tok},
		{"member", w.cand, w.candTok},
		{"manager", w.mgr, w.mgrTok},
		{"braked member", w.alice, w.aliceTok},
		{"agent without a grant", w.bot, w.botTok},
		{"agent with a grant", w.admin, w.adminTok},
		{"agent over its ceiling", w.over, w.overT},
	}
	seen := map[schema.PermissionWhyLinkKind]bool{}
	for _, pr := range principals {
		for _, action := range schema.PermissionWhyActions() {
			channels := []store.Channel{{}}
			if action.ChannelAct() {
				channels = []store.Channel{w.general, w.lobby, w.news}
			}
			for _, ch := range channels {
				t.Run(fmt.Sprintf("%s/%s/%s", pr.name, action, ch.Name), func(t *testing.T) {
					q := url.Values{"action": {string(action)}, "principal": {id(pr.p)}}
					if ch.ID != 0 {
						q.Set("channel", fmt.Sprint(ch.ID))
					}
					res, got := w.why(t, w.rootTok, q)
					if res.code != http.StatusOK {
						t.Fatalf("why = %d %s", res.code, res.body)
					}
					if got.Principal != pr.p.ID || got.Action != action || got.Channel != ch.ID {
						t.Fatalf("answer is about %d %s %d", got.Principal, got.Action, got.Channel)
					}
					if want := w.realDecision(t, pr.p, pr.token, action, ch); got.Allowed != want {
						t.Errorf("allowed = %t, the route decides %t; chain %+v", got.Allowed, want, got.Chain)
					}
					for _, l := range got.Chain {
						seen[l.Kind] = true
					}
				})
			}
		}
	}
	for _, k := range schema.Vocabularies["PermissionWhyLinkKind"] {
		kind := schema.PermissionWhyLinkKind(k)
		if kind == schema.PermissionWhyLinkRoomOwnerStanding {
			if seen[kind] {
				t.Errorf("%s appeared before temporary rooms (B3) exist", kind)
			}
			continue
		}
		if !seen[kind] {
			t.Errorf("no case shows a %s link", kind)
		}
	}
}

// TestPermissionWhyLinks pins one chain per link kind, both ways where the
// world has both.
func TestPermissionWhyLinks(t *testing.T) {
	w := newWhyWorld(t)
	type link struct {
		kind  schema.PermissionWhyLinkKind
		holds bool
	}
	chain := func(r schema.PermissionWhyResponseV1) []link {
		out := make([]link, len(r.Chain))
		for i, l := range r.Chain {
			out[i] = link{l.Kind, l.Holds}
		}
		return out
	}
	const (
		cell    = schema.PermissionWhyLinkRoleCell
		owner   = schema.PermissionWhyLinkOwner
		brake   = schema.PermissionWhyLinkBrake
		member  = schema.PermissionWhyLinkChannelMembership
		posting = schema.PermissionWhyLinkPostingRule
		manager = schema.PermissionWhyLinkManagerStanding
		grant   = schema.PermissionWhyLinkManifestGrant
		sponsor = schema.PermissionWhyLinkSponsorCeiling
		susp    = schema.PermissionWhyLinkSuspendedGrant
	)
	for _, tt := range []struct {
		name    string
		about   store.Principal
		action  schema.PermissionWhyAction
		channel store.Channel
		allowed bool
		want    []link
	}{
		{"owner", w.own2, schema.PermissionWhyChangeServerSettings, store.Channel{}, true, []link{{owner, true}}},
		{"role cell on", w.cand, schema.PermissionWhyUseVoice, store.Channel{}, true, []link{{cell, true}, {brake, true}}},
		{"role cell off", w.cand, schema.PermissionWhyManageMembers, store.Channel{}, false, []link{{cell, false}}},
		{"operator cell off", w.op2, schema.PermissionWhyChangeServerSettings, store.Channel{}, false, []link{{cell, false}}},
		{"brake on a requirement", w.alice, schema.PermissionWhyShareScreen, store.Channel{}, false,
			[]link{{cell, true}, {brake, false}, {cell, true}, {brake, false}}},
		{"invite brake", w.alice, schema.PermissionWhyMakeMemberLinks, store.Channel{}, false, []link{{cell, true}, {brake, false}}},
		{"not a member", w.cand, schema.PermissionWhyRead, w.general, false, []link{{member, false}}},
		{"member", w.cand, schema.PermissionWhyRead, w.lobby, true, []link{{member, true}}},
		{"posting rule refuses", w.cand, schema.PermissionWhyPost, w.news, false, []link{{member, true}, {posting, false}}},
		{"posting rule admits a manager", w.mgr, schema.PermissionWhyPost, w.news, true, []link{{member, true}, {posting, true}}},
		{"manager standing", w.mgr, schema.PermissionWhyManageChannel, w.general, true, []link{{member, true}, {manager, true}}},
		{"no manager standing", w.cand, schema.PermissionWhyManageChannel, w.lobby, false, []link{{member, true}, {manager, false}}},
		{"manage_channels manages without membership", w.op2, schema.PermissionWhyManageChannel, w.news, true, []link{{cell, true}}},
		{"agent grant", w.admin, schema.PermissionWhyManageChannels, store.Channel{}, true, []link{{sponsor, true}, {grant, true}, {susp, true}}},
		{"agent without the grant", w.bot, schema.PermissionWhyManageChannels, store.Channel{}, false, []link{{sponsor, true}, {grant, false}}},
		{"agent grant over the ceiling", w.over, schema.PermissionWhyChangeServerSettings, store.Channel{}, false, []link{{sponsor, true}, {grant, true}, {susp, false}}},
		{"agent channel grant", w.over, schema.PermissionWhyRead, w.general, true, []link{{member, true}, {sponsor, true}, {grant, true}, {susp, true}}},
		{"agent channel grant suspended", w.over, schema.PermissionWhyRead, w.lobby, false, []link{{member, true}, {sponsor, true}, {grant, true}, {susp, false}}},
		{"agent post", w.bot, schema.PermissionWhyPost, w.general, true, []link{{member, true}, {sponsor, true}, {grant, true}, {susp, true}, {posting, true}}},
		{"agents don't use voice", w.bot, schema.PermissionWhyJoinVoice, w.general, false, []link{{member, true}, {grant, false}}},
		{"decide right", w.root, schema.PermissionWhyDecideApprovals, w.general, true, []link{{member, true}, {member, true}}},
		{"no decide right", w.mgr, schema.PermissionWhyDecideApprovals, w.general, false, []link{{member, true}, {member, false}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := url.Values{"action": {string(tt.action)}, "principal": {id(tt.about)}}
			if tt.channel.ID != 0 {
				q.Set("channel", fmt.Sprint(tt.channel.ID))
			}
			res, got := w.why(t, w.rootTok, q)
			if res.code != http.StatusOK {
				t.Fatalf("why = %d %s", res.code, res.body)
			}
			if got.Allowed != tt.allowed || fmt.Sprint(chain(got)) != fmt.Sprint(tt.want) {
				t.Errorf("allowed %t chain %v, want %t %v (%+v)", got.Allowed, chain(got), tt.allowed, tt.want, got.Chain)
			}
		})
	}
}

// TestPermissionWhyCallers: who may ask about whom is the preview's rule,
// through the one function the preview step uses; about yourself any person
// may ask; agents are refused as callers.
func TestPermissionWhyCallers(t *testing.T) {
	w := newWhyWorld(t)
	ask := func(about store.Principal) url.Values {
		return url.Values{"action": {string(schema.PermissionWhyUseVoice)}, "principal": {id(about)}}
	}
	self := url.Values{"action": {string(schema.PermissionWhyUseVoice)}}
	for _, tt := range []struct {
		name   string
		token  string
		q      url.Values
		status int
		code   string
	}{
		{"owner about a member", w.rootTok, ask(w.cand), 200, ""},
		{"owner about an agent", w.rootTok, ask(w.bot), 200, ""},
		{"owner about another owner", w.rootTok, ask(w.own2), 200, ""},
		{"operator about a member", w.op2Tok, ask(w.cand), 200, ""},
		{"operator about an owner", w.op2Tok, ask(w.root), 403, "forbidden"},
		{"operator about an agent", w.op2Tok, ask(w.bot), 200, ""},
		{"operator about an AI administrator", w.op2Tok, ask(w.admin), 403, "forbidden"},
		{"owner about an AI administrator", w.rootTok, ask(w.admin), 200, ""},
		{"member about another member", w.candTok, ask(w.alice), 403, "forbidden"},
		{"member about an unknown id", w.candTok, url.Values{"action": {"use_voice"}, "principal": {"987654321"}}, 403, "forbidden"},
		{"member about herself", w.candTok, self, 200, ""},
		{"member naming herself", w.candTok, ask(w.cand), 200, ""},
		{"braked member about herself", w.aliceTok, self, 200, ""},
		{"owner about an unknown id", w.rootTok, url.Values{"action": {"use_voice"}, "principal": {"987654321"}}, 404, "principal_not_found"},
		{"owner about an id too large", w.rootTok, url.Values{"action": {"use_voice"}, "principal": {"99999999999999999999"}}, 404, "principal_not_found"},
		{"owner about a guest", w.rootTok, ask(w.guest), 404, "principal_not_found"},
		{"agent", w.botTok, self, 403, "forbidden"},
		{"agent with a grant", w.adminTok, ask(w.cand), 403, "forbidden"},
		{"guest", w.guestTok, self, 403, schema.ErrorCodeGuestNotAllowed},
		{"nobody", "", self, 401, "unauthenticated"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res, got := w.why(t, tt.token, tt.q)
			if res.code != tt.status || (tt.code != "" && !strings.Contains(res.body, `"code":"`+tt.code+`"`)) {
				t.Fatalf("= %d %s, want %d %s", res.code, res.body, tt.status, tt.code)
			}
			if res.code == 200 && tt.q.Get("principal") == "" && got.Principal == 0 {
				t.Errorf("an answer about yourself names nobody")
			}
		})
	}

	// A restricted operator is refused naming the first permission it
	// lacks, as preview refuses it; about itself it needs nothing.
	rootActor := fmt.Sprintf("principal:%d", w.root.ID)
	doc, err := w.srv.store.Permissions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.store.PutPermissions(context.Background(), rootActor, w.root.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision,
		Changes: []schema.PermissionChangeV1{
			{Permission: schema.PermActAsMembers, Role: schema.PermissionRoleOperator, Granted: false},
			{Permission: schema.PermManageMembers, Role: schema.PermissionRoleOperator, Granted: false},
		}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/permissions/why?" + ask(w.cand).Encode(), "/v1/preview"} {
		rec := w.doPreview(t, path, w.op2Tok, id(w.cand))
		if rec.code != http.StatusForbidden || !strings.Contains(rec.body, `"code":"permission_denied"`) || !strings.Contains(rec.body, `"permission":"manage_members"`) {
			t.Errorf("%s as a restricted operator = %d %s, want 403 permission_denied manage_members", path, rec.code, rec.body)
		}
	}
	if res, _ := w.why(t, w.op2Tok, self); res.code != http.StatusOK {
		t.Errorf("a restricted operator about itself = %d %s", res.code, res.body)
	}
}

// doPreview sends path with token, and the preview header for /v1/preview.
func (w *whyWorld) doPreview(t *testing.T, path, token, as string) *whyResult {
	t.Helper()
	pw := &previewWorld{&directoryFixture{adminFixture: w.adminFixture}}
	header := ""
	if strings.HasPrefix(path, "/v1/preview") {
		header = as
	}
	rec := pw.preview(t, path, token, header)
	return &whyResult{code: rec.Code, body: rec.Body.String()}
}

// TestPermissionWhyQuery: strict parsing. There is no DM or call action:
// naming one is 400 like any unknown name, and so is a channel act without
// a channel, a permission with one, an unknown parameter or a repeated one.
func TestPermissionWhyQuery(t *testing.T) {
	w := newWhyWorld(t)
	for _, raw := range []string{
		"",
		"action=",
		"action=send_dm",
		"action=dm",
		"action=start_call",
		"action=join_call",
		"action=call",
		"action=Use_Voice",
		"action=read",
		"action=use_voice&channel=1",
		"action=use_voice&action=use_voice",
		"action=use_voice&principal=0",
		"action=use_voice&principal=-3",
		"action=use_voice&principal=+3",
		"action=use_voice&principal=3x",
		"action=read&channel=0",
		"action=use_voice&dry_run=1",
		"action=use_voice&preview_as=3",
		"action=use_voice&%zz",
	} {
		t.Run(raw, func(t *testing.T) {
			rec := w.do(t, "GET", "/v1/permissions/why?"+raw, w.rootTok, "")
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"invalid_request"`) {
				t.Errorf("= %d %s, want 400 invalid_request", rec.Code, rec.Body)
			}
		})
	}
}

// TestPermissionWhyChannelRedaction: a caller who sees every channel
// (manage_channels) is told an unknown channel does not exist; anyone else,
// asking about themselves, gets the same answer for a channel they are not
// in as for one that never existed, and no answer names a channel.
func TestPermissionWhyChannelRedaction(t *testing.T) {
	w := newWhyWorld(t)
	q := func(ch int64) url.Values {
		return url.Values{"action": {string(schema.PermissionWhyPost)}, "channel": {fmt.Sprint(ch)}}
	}
	if rec := w.do(t, "GET", "/v1/permissions/why?"+q(987654321).Encode(), w.rootTok, ""); rec.Code != http.StatusNotFound ||
		!strings.Contains(rec.Body.String(), "channel_not_found") {
		t.Errorf("owner, unknown channel = %d %s, want 404 channel_not_found", rec.Code, rec.Body)
	}
	hidden := w.do(t, "GET", "/v1/permissions/why?"+q(w.general.ID).Encode(), w.candTok, "")
	ghost := w.do(t, "GET", "/v1/permissions/why?"+q(987654321).Encode(), w.candTok, "")
	norm := func(body string, ch int64) string {
		return strings.Replace(body, fmt.Sprintf(`"channel":%d`, ch), `"channel":C`, 1)
	}
	if hidden.Code != http.StatusOK || ghost.Code != http.StatusOK || norm(hidden.Body.String(), w.general.ID) != norm(ghost.Body.String(), 987654321) {
		t.Errorf("a channel she is not in = %d %s, one that never existed = %d %s: they must be the same", hidden.Code, hidden.Body, ghost.Code, ghost.Body)
	}
	for _, ch := range []store.Channel{w.general, w.lobby, w.news} {
		for _, tok := range []string{w.rootTok, w.candTok} {
			body := w.do(t, "GET", "/v1/permissions/why?"+q(ch.ID).Encode(), tok, "").Body.String()
			if strings.Contains(body, ch.Name) {
				t.Errorf("an answer names channel %q: %s", ch.Name, body)
			}
		}
	}
}

// TestPermissionWhyAudited: each answer writes permissions_explained, actor
// the caller and subject the principal asked about; a refusal writes none.
func TestPermissionWhyAudited(t *testing.T) {
	w := newWhyWorld(t)
	count := func() []store.AuditEvent {
		var out []store.AuditEvent
		for _, e := range w.audit(t) {
			if e.Action == AuditPermissionsExplained {
				out = append(out, e)
			}
		}
		return out
	}
	w.why(t, w.rootTok, url.Values{"action": {"read"}, "principal": {id(w.cand)}, "channel": {fmt.Sprint(w.lobby.ID)}})
	w.why(t, w.candTok, url.Values{"action": {"use_voice"}})
	w.why(t, w.candTok, url.Values{"action": {"use_voice"}, "principal": {id(w.alice)}})
	rows := count()
	if len(rows) != 2 {
		t.Fatalf("%d permissions_explained rows, want 2: %+v", len(rows), rows)
	}
	want := []struct{ actor, subject, detail string }{
		{"principal:" + id(w.root), "principal:" + id(w.cand), fmt.Sprintf("action=read channel=%d", w.lobby.ID)},
		{"principal:" + id(w.cand), "principal:" + id(w.cand), "action=use_voice"},
	}
	for i, r := range rows {
		if r.Actor != want[i].actor || r.Subject != want[i].subject || r.Detail != want[i].detail {
			t.Errorf("row %d = %s %s %q, want %+v", i, r.Actor, r.Subject, r.Detail, want[i])
		}
	}
}

// TestPermissionWhySelfAuditThrottle: a self-ask is recorded once per
// credential, action and channel in the window; a different action or
// channel is a new row, and an ask about someone else is a row every time.
func TestPermissionWhySelfAuditThrottle(t *testing.T) {
	w := newWhyWorld(t)
	rows := func() int {
		n := 0
		for _, e := range w.audit(t) {
			if e.Action == AuditPermissionsExplained {
				n++
			}
		}
		return n
	}
	for _, tt := range []struct {
		name  string
		token string
		q     url.Values
		added int
	}{
		{"first self-ask", w.candTok, url.Values{"action": {"use_voice"}}, 1},
		{"the same self-ask again", w.candTok, url.Values{"action": {"use_voice"}}, 0},
		{"the same, naming herself", w.candTok, url.Values{"action": {"use_voice"}, "principal": {id(w.cand)}}, 0},
		{"a different action", w.candTok, url.Values{"action": {"share_screen"}}, 1},
		{"a channel act", w.candTok, url.Values{"action": {"read"}, "channel": {fmt.Sprint(w.lobby.ID)}}, 1},
		{"the same act in another channel", w.candTok, url.Values{"action": {"read"}, "channel": {fmt.Sprint(w.general.ID)}}, 1},
		{"the channel act again", w.candTok, url.Values{"action": {"read"}, "channel": {fmt.Sprint(w.lobby.ID)}}, 0},
		{"about someone else", w.rootTok, url.Values{"action": {"use_voice"}, "principal": {id(w.cand)}}, 1},
		{"about someone else again", w.rootTok, url.Values{"action": {"use_voice"}, "principal": {id(w.cand)}}, 1},
		{"another caller's self-ask", w.aliceTok, url.Values{"action": {"use_voice"}}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := rows()
			if res, _ := w.why(t, tt.token, tt.q); res.code != http.StatusOK {
				t.Fatalf("why = %d %s", res.code, res.body)
			}
			if got := rows() - before; got != tt.added {
				t.Errorf("%d rows written, want %d", got, tt.added)
			}
		})
	}
}

// TestWhyAuditThrottleWindow: a reservation stands for the window, then
// lapses; forget undoes one; a clock that went back does not suppress.
func TestWhyAuditThrottleWindow(t *testing.T) {
	var th whyAuditThrottle
	k := whyAuditKey{credential: 1, action: schema.PermissionWhyUseVoice}
	t0 := time.Unix(1_000_000, 0)
	for _, step := range []struct {
		at     time.Duration
		forget bool
		want   bool
	}{
		{0, false, true},
		{time.Minute, false, false},
		{whySelfAuditWindow - time.Second, false, false},
		{whySelfAuditWindow, false, true},
		{whySelfAuditWindow + time.Second, true, true},
		{whySelfAuditWindow + 2*time.Second, false, false},
		{-time.Hour, false, true},
	} {
		if step.forget {
			th.forget(k)
		}
		if got := th.reserve(k, t0.Add(step.at)); got != step.want {
			t.Errorf("reserve at %v (forget %t) = %t, want %t", step.at, step.forget, got, step.want)
		}
	}
}
