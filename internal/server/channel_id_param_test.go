package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// movedNameFixture is a channel "alpha" that was renamed to "alpha-2" and
// whose name another channel then took (issue #3736). Alice manages both, bob
// is in both, and carol is only in the first: the second is one she may not
// know of.
type movedNameFixture struct {
	*memberFixture
	meant, taker store.Channel
	bob          store.Principal
	bobTok       string
	// Messages of alice's in the taker: what a request meant for the first
	// channel would act on.
	msg int64
}

func newMovedNameFixture(t *testing.T) *movedNameFixture {
	t.Helper()
	f := &movedNameFixture{memberFixture: newMemberFixture(t)}
	ctx := context.Background()
	st := f.srv.store
	f.srv.cfg.MaxUploadBytes = testUploadLimit
	var err error
	if f.bob, err = st.CreatePrincipal(ctx, store.PrincipalHuman, "bob"); err != nil {
		t.Fatal(err)
	}
	if _, f.bobTok, err = st.CreateCredential(ctx, "system", f.bob.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	f.meant = f.alpha
	f.rename(t, f.meant.ID, "alpha", "alpha-2")
	if f.taker, err = st.CreateChannel(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct{ channel, principal int64 }{
		{f.meant.ID, f.bob.ID}, {f.meant.ID, f.carol.ID}, {f.taker.ID, f.alice.ID}, {f.taker.ID, f.bob.ID},
		{f.taker.ID, f.root.ID}, // so that the channel is not left empty
	} {
		if _, err := st.AddChannelMember(ctx, "system", m.channel, m.principal, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int64{f.meant.ID, f.taker.ID} {
		if _, err := st.SetChannelMemberManages(ctx, "system", id, f.alice.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	// A manager acts only on a member who decides no approvals.
	if _, err := st.SetChannelMemberCanDecide(ctx, "system", f.taker.ID, f.bob.ID, false); err != nil {
		t.Fatal(err)
	}
	setAgentManifest(t, f.srv, f.bot.ID, nil, f.general.ID, f.meant.ID)
	f.msg = f.postAs(t, f.aliceTok, "alpha", "hello taker")
	return f
}

func (f *movedNameFixture) rename(t *testing.T, id int64, from, to string) {
	t.Helper()
	if _, err := f.srv.store.RenameChannel(context.Background(), "system", id, from, to, time.Now()); err != nil {
		t.Fatalf("rename %s to %s: %v", from, to, err)
	}
}

func (f *movedNameFixture) bodies(t *testing.T, channel int64) []string {
	t.Helper()
	msgs, err := f.srv.store.ListVisibleMessages(context.Background(), channel, store.ChannelWideOnly, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Body)
	}
	return out
}

// channelIDRoute is a request that names a channel, with its status when the
// id is the named channel's own or absent. %s in the path is the channel name.
type channelIDRoute struct {
	name, method, path, body string
	ws                       bool
	want                     int
	// managerOnly rows are refused to anyone else by the route's guard, before
	// the id is looked at.
	managerOnly bool
}

func (f *movedNameFixture) channelIDRoutes(t *testing.T) []channelIDRoute {
	t.Helper()
	rec := f.do(t, "POST", "/v1/sessions", f.aliceTok, `{"client":"test"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("session: %d %s", rec.Code, rec.Body)
	}
	const ok, created, none, upgraded = http.StatusOK, http.StatusCreated, http.StatusNoContent, http.StatusSwitchingProtocols
	msg := fmt.Sprintf("/v2/channels/%%s/messages/%d", f.msg)
	// The rows that undo or end what the ones before them need come last.
	return []channelIDRoute{
		{name: "v0 post", method: "POST", path: "/v0/channels/%s/messages", body: `{"body":"x"}`, want: created},
		{name: "v1 post", method: "POST", path: "/v1/channels/%s/messages", body: `{"body":"x"}`, want: created},
		{name: "post", method: "POST", path: "/v2/channels/%s/messages", body: `{"body":"x"}`, want: created},
		{name: "whisper", method: "POST", path: "/v2/channels/%s/messages", body: fmt.Sprintf(`{"body":"x","audience":{"kind":"principals","principal_ids":[%d]}}`, f.bob.ID), want: created},
		{name: "reply", method: "POST", path: "/v2/channels/%s/messages", body: fmt.Sprintf(`{"body":"x","thread_root_id":%d}`, f.msg), want: created},
		{name: "upload", method: "POST", path: "/v2/channels/%s/files?filename=a.txt", body: "bytes", want: created},
		{name: "typing", method: "POST", path: "/v2/channels/%s/typing", body: `{}`, want: none},
		{name: "typing in a thread", method: "POST", path: "/v2/channels/%s/typing", body: fmt.Sprintf(`{"thread_root_id":%d}`, f.msg), want: none},
		{name: "v0 history", method: "GET", path: "/v0/channels/%s/messages", want: ok},
		{name: "v1 history", method: "GET", path: "/v1/channels/%s/messages", want: ok},
		{name: "history", method: "GET", path: "/v2/channels/%s/messages", want: ok},
		{name: "search", method: "GET", path: "/v2/channels/%s/messages/search?q=hello", want: ok},
		{name: "notices", method: "GET", path: "/v1/channels/%s/notices", want: ok},
		{name: "members", method: "GET", path: "/v1/channels/%s/members", want: ok},
		{name: "authors", method: "GET", path: "/v1/channels/%s/authors?ids=1", want: ok},
		{name: "nets", method: "GET", path: "/v1/channels/%s/nets", want: ok},
		{name: "sessions", method: "GET", path: "/v1/sessions?channel=%s", want: ok},
		{name: "runs", method: "GET", path: "/v1/runs?channel=%s", want: ok},
		{name: "read mark", method: "PUT", path: "/v1/channels/%s/read-state", body: fmt.Sprintf(`{"last_read_id":%d}`, f.msg), want: ok},
		{name: "set reaction", method: "PUT", path: msg + "/reactions/👍", want: ok},
		{name: "reactions", method: "GET", path: fmt.Sprintf("/v2/channels/%%s/reactions?messages=%d", f.msg), want: ok},
		{name: "reactions of a message", method: "GET", path: msg + "/reactions", want: ok},
		{name: "reactors", method: "GET", path: msg + "/reactions/👍", want: ok},
		{name: "remove reaction", method: "DELETE", path: msg + "/reactions/👍", want: ok},
		{name: "edit", method: "PUT", path: msg + "/body", body: `{"body":"edited"}`, want: ok},
		{name: "revisions", method: "GET", path: msg + "/revisions", want: ok},
		{name: "v0 message socket", path: "/v0/ws?channel=%s", ws: true, want: upgraded},
		{name: "v1 message socket", path: "/v1/ws?channel=%s", ws: true, want: upgraded},
		{name: "message socket", path: "/v2/ws?channel=%s&after=0", ws: true, want: upgraded},
		{name: "events socket", path: "/v1/events/ws?channel=%s", ws: true, want: upgraded},
		{name: "remove a reaction", method: "DELETE", path: msg + fmt.Sprintf("/reactions/👍/%d", f.bob.ID), want: ok, managerOnly: true},
		{name: "remove a reactor", method: "DELETE", path: msg + fmt.Sprintf("/reactors/%d", f.bob.ID), want: ok, managerOnly: true},
		{name: "bans", method: "GET", path: "/v1/channels/%s/bans", want: ok, managerOnly: true},
		{name: "voice removal", method: "DELETE", path: "/v1/channels/%s/voice/participants/" + fmt.Sprint(f.bob.ID), want: none, managerOnly: true},
		{name: "voice mute", method: "PUT", path: "/v1/channels/%s/voice/participants/" + fmt.Sprint(f.bob.ID) + "/mute", want: none, managerOnly: true},
		{name: "voice mutes", method: "GET", path: "/v1/channels/%s/voice/mutes", want: ok, managerOnly: true},
		{name: "voice unmute", method: "DELETE", path: "/v1/channels/%s/voice/participants/" + fmt.Sprint(f.bob.ID) + "/mute", want: none, managerOnly: true},
		{name: "member put", method: "PUT", path: "/v1/channels/%s/members/" + fmt.Sprint(f.bob.ID), body: `{}`, want: none, managerOnly: true},
		{name: "member add", method: "POST", path: "/v1/channels/%s/members", body: `{"name":"bob"}`, want: ok, managerOnly: true},
		{name: "ban", method: "PUT", path: "/v1/channels/%s/bans/" + fmt.Sprint(f.bob.ID), want: none, managerOnly: true},
		{name: "unban", method: "DELETE", path: "/v1/channels/%s/bans/" + fmt.Sprint(f.bob.ID), want: none, managerOnly: true},
		{name: "member removal", method: "DELETE", path: "/v1/channels/%s/members/" + fmt.Sprint(f.bob.ID), want: none, managerOnly: true},
		{name: "remove own message", method: "DELETE", path: msg + "/own", want: none},
		{name: "remove message", method: "DELETE", path: msg, want: none, managerOnly: true},
		{name: "leave", method: "POST", path: "/v1/channels/%s/leave", want: none},
	}
}

func (r channelIDRoute) at(channel, query string) string {
	path := fmt.Sprintf(r.path, channel)
	if query == "" {
		return path
	}
	if strings.Contains(path, "?") {
		return path + "&" + query
	}
	return path + "?" + query
}

// TestChannelIDParam runs every route that takes the caller's own id for the
// channel it names (issue #3736). The id of another channel is refused and
// changes nothing; a value that is not one positive integer is a 400; and the
// right id answers as the name alone does.
func TestChannelIDParam(t *testing.T) {
	f := newMovedNameFixture(t)
	base := wsTestServer(t, f.srv)
	call := func(t *testing.T, r channelIDRoute, channel, query, token string) wireResult {
		t.Helper()
		if r.ws {
			return callWS(t, base, r.at(channel, query), token)
		}
		return f.callREST(t, r.method, r.at(channel, query), token, r.body)
	}
	routes := f.channelIDRoutes(t)
	rows, taker, meant := len(f.audit(t)), f.bodies(t, f.taker.ID), f.bodies(t, f.meant.ID)
	held, err := f.srv.store.ListChannelMembers(context.Background(), f.taker.ID)
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range routes {
		for _, bad := range []struct {
			query, code string
			status      int
		}{
			{fmt.Sprintf("channel_id=%d", f.meant.ID), schema.ErrorCodeChannelMismatch, http.StatusConflict},
			{"channel_id=999999", schema.ErrorCodeChannelMismatch, http.StatusConflict},
			{"channel_id=", "invalid_request", http.StatusBadRequest},
			{"channel_id=0", "invalid_request", http.StatusBadRequest},
			{"channel_id=-1", "invalid_request", http.StatusBadRequest},
			{"channel_id=alpha", "invalid_request", http.StatusBadRequest},
			{fmt.Sprintf("channel_id=%d&channel_id=%[1]d", f.taker.ID), "invalid_request", http.StatusBadRequest},
			// Pairs that url.URL.Query drops without a word.
			{fmt.Sprintf("channel_id=%d;", f.meant.ID), "invalid_request", http.StatusBadRequest},
			{fmt.Sprintf("channel_id=%d%%zz", f.taker.ID), "invalid_request", http.StatusBadRequest},
		} {
			t.Run(r.name+"/"+bad.query, func(t *testing.T) {
				got := call(t, r, "alpha", bad.query, f.aliceTok)
				if got.status != bad.status || errCode(t, got.body) != bad.code {
					t.Fatalf("got %d %s, want %d %s", got.status, got.body, bad.status, bad.code)
				}
			})
		}
	}
	after, err := f.srv.store.ListChannelMembers(context.Background(), f.taker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.bodies(t, f.taker.ID); fmt.Sprint(got) != fmt.Sprint(taker) {
		t.Errorf("the taker holds %q after the refusals, want %q", got, taker)
	}
	if got := f.bodies(t, f.meant.ID); fmt.Sprint(got) != fmt.Sprint(meant) {
		t.Errorf("the meant channel holds %q after the refusals, want %q", got, meant)
	}
	if fmt.Sprint(after) != fmt.Sprint(held) {
		t.Errorf("members changed by refused requests:\n got  %v\n want %v", after, held)
	}
	if got := len(f.audit(t)); got != rows {
		t.Errorf("refused requests wrote %d audit rows", got-rows)
	}

	// Someone who may not see the channel that has the name now is told what
	// they are told of any unknown name: neither that it exists nor that the
	// id they gave is another one's.
	for _, r := range routes {
		for _, query := range []string{fmt.Sprintf("channel_id=%d", f.meant.ID), "channel_id=0", "channel_id=%zz", ""} {
			t.Run(r.name+"/hidden/"+query, func(t *testing.T) {
				got, ref := call(t, r, "alpha", query, f.carolTok), call(t, r, "nosuch", query, f.carolTok)
				if got != ref || got.status != http.StatusNotFound || errCode(t, got.body) != "channel_not_found" {
					t.Fatalf("got %+v, want the unknown channel's 404 %+v", got, ref)
				}
			})
		}
	}

	for _, with := range []string{fmt.Sprintf("channel_id=%d", f.taker.ID), ""} {
		f := newMovedNameFixture(t)
		base = wsTestServer(t, f.srv)
		for _, r := range f.channelIDRoutes(t) {
			name := "/right id"
			if with == "" {
				name = "/name alone"
			}
			t.Run(r.name+name, func(t *testing.T) {
				var got wireResult
				if r.ws {
					got = callWS(t, base, r.at("alpha", with), f.aliceTok)
				} else {
					got = f.callREST(t, r.method, r.at("alpha", with), f.aliceTok, r.body)
				}
				if got.status != r.want {
					t.Fatalf("got %d %s, want %d", got.status, got.body, r.want)
				}
			})
		}
	}
}

// TestChannelIDParamRenameDuringPost: the id is compared before the insert and
// the insert goes by that id, so a rename that commits in between, with the
// name taken by another channel, cannot move the message (issue #3736).
func TestChannelIDParamRenameDuringPost(t *testing.T) {
	f := newMemberFixture(t)
	ctx := context.Background()
	var taker store.Channel
	f.srv.beforeMessageInsert = func() {
		if _, err := f.srv.store.RenameChannel(ctx, "system", f.alpha.ID, "alpha", "alpha-2", time.Now()); err != nil {
			t.Errorf("rename: %v", err)
		}
		var err error
		if taker, err = f.srv.store.CreateChannel(ctx, "alpha"); err != nil {
			t.Errorf("take the name: %v", err)
		}
		if _, err := f.srv.store.AddChannelMember(ctx, "system", taker.ID, f.alice.ID, 0); err != nil {
			t.Errorf("join the taker: %v", err)
		}
	}
	res := f.callREST(t, "POST", fmt.Sprintf("/v2/channels/alpha/messages?channel_id=%d", f.alpha.ID), f.aliceTok, `{"body":"for the first"}`)
	if res.status != http.StatusCreated {
		t.Fatalf("got %d %s, want 201", res.status, res.body)
	}
	for id, want := range map[int64]int{f.alpha.ID: 1, taker.ID: 0} {
		if n, err := f.srv.store.CountMessages(ctx, id); err != nil || n != want {
			t.Errorf("channel %d holds %d messages (%v), want %d", id, n, err, want)
		}
	}

	// The next request under the old name is refused, and stored nowhere.
	f.srv.beforeMessageInsert = nil
	res = f.callREST(t, "POST", fmt.Sprintf("/v2/channels/alpha/messages?channel_id=%d", f.alpha.ID), f.aliceTok, `{"body":"again"}`)
	if res.status != http.StatusConflict || errCode(t, res.body) != schema.ErrorCodeChannelMismatch {
		t.Fatalf("got %d %s, want 409 channel_mismatch", res.status, res.body)
	}
	if n, err := f.srv.store.CountMessages(ctx, taker.ID); err != nil || n != 0 {
		t.Errorf("the taker holds %d messages (%v), want none", n, err)
	}
}

// TestChannelIDParamAgent: an agent's manifest decides before its channel_id
// is compared, on every way it posts. One that the manifest refuses in the
// channel that has the name now is refused, and audited, as without the id;
// one that it allows is told the mismatch, and nothing is stored.
func TestChannelIDParamAgent(t *testing.T) {
	ctx := context.Background()
	setUp := func(t *testing.T, permissions ...schema.ChannelPermission) (*movedNameFixture, []channelIDRoute) {
		f := newMovedNameFixture(t)
		if _, err := f.srv.store.AddChannelMember(ctx, "system", f.taker.ID, f.bot.ID, 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.bot.ID, schema.PutAgentManifestRequestV1{
			DisplayName: "bot", Tier: schema.AgentTierC, Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost},
			Channels: []schema.ChannelGrant{{ChannelID: f.taker.ID, Permissions: permissions}},
		}); err != nil {
			t.Fatal(err)
		}
		ensureTestSponsor(t, f.srv, f.bot.ID)
		const messages = "/v2/channels/%s/messages"
		return f, []channelIDRoute{
			{name: "post", method: "POST", path: messages, body: `{"body":"x"}`},
			{name: "whisper", method: "POST", path: messages, body: fmt.Sprintf(`{"body":"x","audience":{"kind":"principals","principal_ids":[%d]}}`, f.bob.ID)},
			{name: "reply", method: "POST", path: messages, body: fmt.Sprintf(`{"body":"x","thread_root_id":%d}`, f.msg)},
			{name: "reaction", method: "PUT", path: messages + fmt.Sprintf("/%d/reactions/👍", f.msg)},
		}
	}

	t.Run("refused by its manifest", func(t *testing.T) {
		f, routes := setUp(t, schema.ChannelPermissionRead)
		denials := func() int { return countAction(f.audit(t), "access_denied") }
		for _, r := range routes {
			for _, query := range []string{"", fmt.Sprintf("channel_id=%d", f.meant.ID), "channel_id=0"} {
				before := denials()
				res := f.callREST(t, r.method, r.at("alpha", query), f.botTok, r.body)
				if res.status != http.StatusForbidden || errCode(t, res.body) != "forbidden" || denials() != before+1 {
					t.Errorf("%s %q: got %d %s with %d denials, want 403 forbidden with 1", r.name, query, res.status, res.body, denials()-before)
				}
			}
		}
	})
	t.Run("allowed by its manifest", func(t *testing.T) {
		f, routes := setUp(t, schema.ChannelPermissionRead, schema.ChannelPermissionPost, schema.ChannelPermissionWhisper)
		// What the agent would answer in the channel it means.
		theirs := f.postAs(t, f.aliceTok, "alpha-2", "in the first")
		routes = append(routes,
			channelIDRoute{name: "reply to its own channel's", method: "POST", path: "/v2/channels/%s/messages", body: fmt.Sprintf(`{"body":"x","thread_root_id":%d}`, theirs)},
			channelIDRoute{name: "reaction to its own channel's", method: "PUT", path: fmt.Sprintf("/v2/channels/%%s/messages/%d/reactions/👍", theirs)})
		count := func() int {
			n, err := f.srv.store.CountMessages(ctx, f.taker.ID)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		before := count()
		for _, r := range routes {
			res := f.callREST(t, r.method, r.at("alpha", fmt.Sprintf("channel_id=%d", f.meant.ID)), f.botTok, r.body)
			if res.status != http.StatusConflict || errCode(t, res.body) != schema.ErrorCodeChannelMismatch {
				t.Errorf("%s: got %d %s, want 409 channel_mismatch", r.name, res.status, res.body)
			}
		}
		if n := count(); n != before {
			t.Errorf("the taker holds %d messages, want %d", n, before)
		}
		for _, r := range routes[:4] {
			if res := f.callREST(t, r.method, r.at("alpha", fmt.Sprintf("channel_id=%d", f.taker.ID)), f.botTok, r.body); res.status/100 != 2 {
				t.Errorf("%s with the right id: %d %s", r.name, res.status, res.body)
			}
		}
	})
}

// TestChannelIDParamAgentAddsMember: an agent's add to a channel it made
// compares the id there, and nowhere else: about any other channel it is told
// what it was told without one.
func TestChannelIDParamAgentAddsMember(t *testing.T) {
	f := newMemberGrantFixture(t, schema.CapabilityChannelsCreateOwned)
	sibling, _ := f.newAgent(t, "sibling")
	own, code, body := f.createAs(t, f.agentTok, "agent-room", schema.ChannelPrivate)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	// One it is in and did not make.
	general, err := f.srv.store.ChannelByName(context.Background(), "general")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.AddChannelMember(context.Background(), "system", general.ID, f.agent.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.CreateUnownedChannel(context.Background(), "system", "vault", schema.ChannelPrivate); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		channel, query string
		status         int
		code           string
	}{
		{"agent-room", fmt.Sprintf("?channel_id=%d", own.ID+100), http.StatusConflict, schema.ErrorCodeChannelMismatch},
		{"agent-room", "?channel_id=x", http.StatusBadRequest, "invalid_request"},
		{"vault", fmt.Sprintf("?channel_id=%d", own.ID), http.StatusNotFound, "channel_not_found"},
		{"nosuch", fmt.Sprintf("?channel_id=%d", own.ID), http.StatusNotFound, "channel_not_found"},
		{"general", fmt.Sprintf("?channel_id=%d", own.ID), http.StatusForbidden, "forbidden"},
	} {
		rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/%s/members/%d%s", tt.channel, sibling.ID, tt.query), f.agentTok, "")
		if rec.Code != tt.status || errCode(t, rec.Body.String()) != tt.code {
			t.Errorf("%s%s: got %d %s, want %d %s", tt.channel, tt.query, rec.Code, rec.Body, tt.status, tt.code)
		}
	}
	if in, err := f.srv.store.IsChannelMember(context.Background(), own.ID, sibling.ID); err != nil || in {
		t.Errorf("the refused adds made a member (%v, %v)", in, err)
	}
	if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/agent-room/members/%d?channel_id=%d", sibling.ID, own.ID), f.agentTok, ""); rec.Code != http.StatusNoContent {
		t.Errorf("with the right id: %d %s", rec.Code, rec.Body)
	}
}

// TestChannelIDParamHooks: a webhook posts to the channel it is bound to; a
// channel_id in its address, of whatever form, is ignored.
func TestChannelIDParamHooks(t *testing.T) {
	f := newMovedNameFixture(t)
	for _, hook := range []struct {
		format schema.HookFormat
		body   string
	}{
		{schema.HookFormatConch, `{"body":"%s"}`},
		{schema.HookFormatDiscord, `{"content":"%s"}`},
		{schema.HookFormatSlack, `{"text":"%s"}`},
	} {
		token := "hook-token-" + string(hook.format)
		if _, err := f.srv.store.CreateHookWithFormat(context.Background(), "system", token, "", hook.format, f.taker.ID, f.alice.ID); err != nil {
			t.Fatal(err)
		}
		for i, query := range []string{fmt.Sprintf("channel_id=%d", f.meant.ID), "channel_id=x", "channel_id=%zz"} {
			said := fmt.Sprintf("%s %d", hook.format, i)
			if rec := f.do(t, "POST", "/v1/hooks/"+token+"?wait=true&"+query, "", fmt.Sprintf(hook.body, said)); rec.Code/100 != 2 {
				t.Errorf("%s ?%s: %d %s", hook.format, query, rec.Code, rec.Body)
			}
			if got := f.bodies(t, f.taker.ID); got[len(got)-1] != said {
				t.Errorf("%s ?%s: the hook's channel ends with %q, want %q", hook.format, query, got[len(got)-1], said)
			}
		}
	}
}

// channelIDCheckedElsewhere names the routes that compare channel_id and are
// tested for it outside TestChannelIDParam's table, by the test.
var channelIDCheckedElsewhere = map[string]string{
	"POST /v1/channels/{channel}/voice/companion":              "TestVoiceCompanionChannelPrecondition",
	"DELETE /v1/channels/{channel}/voice/companion":            "TestVoiceCompanionChannelPrecondition",
	"PUT /v1/channels/{channel}/voice/companion/audio":         "TestVoiceCompanionChannelPrecondition",
	"DELETE /v1/channels/{channel}/voice/companion/audio":      "TestVoiceCompanionChannelPrecondition",
	"POST /v2/channels/{channel}/translations":                 "TestChannelIDParamEveryRoute",
	"GET /v2/channels/{channel}/messages/{message_id}/context": "TestBotContextRoute",
}

const (
	ignoresIDVoice  = "voice: the channel's id is in the session's answer (#3721), and the clients compare it (#3722)"
	ignoresIDNets   = "net changes: an operator's, by the name they wrote; no client sends the id"
	ignoresIDPolicy = "the bot policy: an operator's, by the name they wrote; no client sends the id"
	ignoresIDByID   = "names the channel by its id, which no rename moves"
	ignoresIDBody   = "names its channels in the body, by id or, for MCP and admin actions, by the name on purpose"
)

// channelIDIgnored names the routes that take a channel and do not read
// channel_id, by the reason.
var channelIDIgnored = map[string]string{
	"POST /v1/channels/{channel}/join": "the caller is not in the channel: a 409 would tell them that one they may not see holds the name",

	"POST /v1/channels/{channel}/voice/session":       ignoresIDVoice,
	"GET /v1/channels/{channel}/voice/session":        ignoresIDVoice,
	"POST /v1/channels/{channel}/voice/transmit":      ignoresIDVoice,
	"PUT /v1/channels/{channel}/voice/presence-state": ignoresIDVoice,
	"POST /v1/channels/{channel}/voice/share":         ignoresIDVoice,
	"DELETE /v1/channels/{channel}/voice/share":       ignoresIDVoice,
	"POST /v1/channels/{channel}/voice/camera":        ignoresIDVoice,
	"DELETE /v1/channels/{channel}/voice/camera":      ignoresIDVoice,
	"GET /v1/channels/{channel}/voice":                ignoresIDVoice,
	"GET /v1/voice/ws":                                ignoresIDVoice,

	"POST /v1/channels/{channel}/nets":                                ignoresIDNets,
	"DELETE /v1/channels/{channel}/nets/{net}":                        ignoresIDNets,
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}":    ignoresIDNets,
	"DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}": ignoresIDNets,
	"GET /v1/channels/{channel}/bot-policy":                           ignoresIDPolicy,
	"PUT /v1/channels/{channel}/bot-policy":                           ignoresIDPolicy,

	"PUT /v1/channels/{id}/settings":                 ignoresIDByID,
	"PUT /v1/channels/{id}/name":                     ignoresIDByID,
	"PUT /v1/channels/{id}/topic":                    ignoresIDByID,
	"POST /v1/channels/{lobby}/temporary-rooms":      ignoresIDByID,
	"PUT /v1/temporary-rooms/{id}":                   ignoresIDByID,
	"POST /v1/temporary-rooms/{id}/join":             ignoresIDByID,
	"DELETE /v1/temporary-rooms/{id}":                ignoresIDByID,
	"GET /v1/temporary-rooms/{id}/messages":          ignoresIDByID,
	"GET /v1/notifications/channels/{channel_id}":    ignoresIDByID,
	"PATCH /v1/notifications/channels/{channel_id}":  ignoresIDByID,
	"DELETE /v1/notifications/channels/{channel_id}": ignoresIDByID,
	"GET /v1/permissions/why":                        ignoresIDByID,

	"POST /v1/sessions/{id}/runs":               ignoresIDBody,
	"PUT /v1/principals/{id}/manifest":          ignoresIDBody,
	"PUT /v1/agents/settings":                   ignoresIDBody,
	"POST /v1/admin/actions":                    ignoresIDBody,
	"POST /v1/hooks":                            ignoresIDBody,
	"POST /v2/invites":                          ignoresIDBody,
	"POST /v2/invites/redeem":                   ignoresIDBody,
	"PUT /v1/join/settings":                     ignoresIDBody,
	"POST /v1/approvals":                        ignoresIDBody,
	"/mcp":                                      ignoresIDBody,
	"POST /v1/agents/scope-requests/{id}/apply": ignoresIDBody,
	"PUT /v1/notifications/preferences":         ignoresIDBody,
}

// TestChannelIDParamEveryRoute: each route that takes a channel either
// compares channel_id, and a test shows it, or is listed above with the reason
// why not. The routes are those with a {channel} in their pattern and those of
// routeRoomPolicies, in which TestRouteTable demands every route that takes a
// channel in its path, its query or its body.
func TestChannelIDParamEveryRoute(t *testing.T) {
	f := newMovedNameFixture(t)
	checked := map[string]string{}
	for _, r := range f.channelIDRoutes(t) {
		method := r.method
		if r.ws {
			method = "GET"
		}
		req := httptest.NewRequest(method, r.at("alpha", ""), nil)
		_, pattern := f.srv.mux.Handler(req)
		checked[pattern] = "TestChannelIDParam"
	}
	for pattern, test := range channelIDCheckedElsewhere {
		if by, twice := checked[pattern]; twice {
			t.Errorf("%s: listed as checked by %s, and %s has it", pattern, test, by)
		}
		checked[pattern] = test
	}

	takes := map[string]bool{}
	for pattern := range routeRoomPolicies {
		takes[pattern] = true
	}
	for _, rt := range f.srv.routeTable() {
		if strings.Contains(rt.pattern, "{channel}") {
			takes[rt.pattern] = true
		}
	}
	for pattern := range takes {
		_, checks := checked[pattern]
		reason, ignores := channelIDIgnored[pattern]
		switch {
		case checks == ignores:
			t.Errorf("%s: checks channel_id %v, ignores it %v: add it to channelIDRoutes, or to channelIDIgnored with the reason", pattern, checks, ignores)
		case ignores && reason == "":
			t.Errorf("%s: no reason given", pattern)
		}
	}
	for _, listed := range []map[string]string{checked, channelIDIgnored} {
		for pattern := range listed {
			if !takes[pattern] {
				t.Errorf("%s: listed, and no route that takes a channel", pattern)
			}
		}
	}

	// The gate of the translations route is before what it needs.
	res := f.callREST(t, "POST", fmt.Sprintf("/v2/channels/alpha/translations?channel_id=%d", f.meant.ID), f.aliceTok, `{}`)
	if res.status != http.StatusConflict || errCode(t, res.body) != schema.ErrorCodeChannelMismatch {
		t.Errorf("translations: got %d %s, want 409 channel_mismatch", res.status, res.body)
	}
}
