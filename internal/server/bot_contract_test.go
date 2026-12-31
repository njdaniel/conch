package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Server chatbots, SB3 (issue #2926; server-chatbots.md §2.2, §2.4, §2.5):
// the dispositions, the context route, the bound writes, cancel-only
// interventions and the channel bot policy.

// botWorld is a botFixture whose helper is an enabled, self-hosted server
// bot with read, post and whisper in #general, and carol, a second person
// in #general.
type botWorld struct {
	*botFixture
	rev      int64
	carol    store.Principal
	carolTok string
}

func newBotWorld(t *testing.T) *botWorld {
	t.Helper()
	ctx := context.Background()
	w := &botWorld{botFixture: newBotFixture(t)}
	m := botTestManifest(w.general.ID)
	m.Channels[0].Permissions = append(m.Channels[0].Permissions, schema.ChannelPermissionWhisper)
	if _, _, err := w.srv.store.PutAgentManifest(ctx, "system", w.helper.ID, m); err != nil {
		t.Fatal(err)
	}
	w.rev = w.profile(t, true).Revision
	var err error
	if w.carol, err = w.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "carol"); err != nil {
		t.Fatal(err)
	}
	if _, w.carolTok, err = w.srv.store.CreateCredential(ctx, "system", w.carol.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.store.AddChannelMember(ctx, "system", w.general.ID, w.carol.ID, 0); err != nil {
		t.Fatal(err)
	}
	return w
}

// sponsoredByOperator moves the helper to a sponsor with a ceiling: an
// operator who is an ordinary member of #general, so every grant the helper
// has is within it. The move ended the helper's credential, so it gets a new
// one.
func (w *botWorld) sponsoredByOperator(t *testing.T) store.Principal {
	t.Helper()
	sponsor, _ := newOperator(t, w.authFixture)
	seatOrdinary(t, w.srv, w.general.ID, sponsor.ID)
	if _, err := w.srv.store.SetAgentSponsor(context.Background(), auditPrincipal(w.root.ID), w.root.ID, w.helper.ID, sponsor.ID); err != nil {
		t.Fatal(err)
	}
	w.helperTok = newAgentToken(t, w.srv, w.helper.ID)
	return sponsor
}

// post is POST /v2/channels/general/messages as the bearer of tok.
func (w *botWorld) post(t *testing.T, tok string, req schema.PostMessageRequestV2) schema.MessageV2 {
	t.Helper()
	rec := w.do(t, http.MethodPost, "/v2/channels/general/messages", tok, inviteJSON(t, req))
	if rec.Code != http.StatusCreated {
		t.Fatalf("post %q = %d %s", req.Body, rec.Code, rec.Body)
	}
	var out schema.PostMessageResponseV2
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Message
}

func (w *botWorld) whisper(to ...int64) *schema.Audience {
	return &schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: to}
}

// reply is the bot's POST of body answering trigger.
func (w *botWorld) reply(t *testing.T, trigger int64, body string) *httptest.ResponseRecorder {
	t.Helper()
	return w.do(t, http.MethodPost, "/v2/channels/general/messages", w.helperTok,
		inviteJSON(t, schema.PostMessageRequestV2{Body: body, InReplyTo: trigger, BotRevision: w.rev}))
}

func (w *botWorld) context(t *testing.T, trigger int64, query string) *httptest.ResponseRecorder {
	t.Helper()
	return w.do(t, http.MethodGet, fmt.Sprintf("/v2/channels/general/messages/%d/context?%s", trigger, query), w.helperTok, "")
}

// denied reports whether an access_denied row for the helper names reason.
func (w *botWorld) denied(t *testing.T, reason string) bool {
	t.Helper()
	for _, e := range w.audit(t) {
		if e.Action == "access_denied" && e.Actor == fmt.Sprintf("principal:%d", w.helper.ID) && strings.Contains(e.Detail, "reason="+reason) {
			return true
		}
	}
	return false
}

// botDispositionGaps names every entry point with no disposition, and every
// disposition that names no entry point.
func botDispositionGaps(patterns, tools []string) []string {
	var gaps []string
	check := func(kind string, names []string, table map[string]botDisposition) {
		seen := map[string]bool{}
		for _, n := range names {
			seen[n] = true
			if _, ok := table[n]; !ok {
				gaps = append(gaps, kind+" "+n+" has no disposition")
			}
		}
		for n := range table {
			if !seen[n] {
				gaps = append(gaps, kind+" disposition "+n+" names nothing registered")
			}
		}
	}
	check("route", patterns, botRouteDispositions)
	check("tool", tools, botToolDispositions)
	slices.Sort(gaps)
	return gaps
}

func registeredEntryPoints(srv *Server) (patterns, tools []string) {
	for _, rt := range srv.routes {
		patterns = append(patterns, rt.pattern)
	}
	// The web client's two routes are registered only when one is built in;
	// their rows stand all the same.
	if !slices.Contains(patterns, "GET /app/") {
		patterns = append(patterns, "GET /app/", "GET /{$}")
	}
	for tool := range schema.MCPToolCapabilities() {
		tools = append(tools, tool)
	}
	return patterns, tools
}

// Every registered route and MCP tool has exactly one disposition row
// (design §2.2(1)), and the table names nothing that is not registered.
func TestBotDispositionsCoverEveryEntryPoint(t *testing.T) {
	srv := newTestServer(t)
	patterns, tools := registeredEntryPoints(srv)
	if gaps := botDispositionGaps(patterns, tools); len(gaps) > 0 {
		t.Fatalf("disposition table out of step with the registries:\n%s", strings.Join(gaps, "\n"))
	}
}

// The companion: a route or tool registered with no row is a failure of
// the check above, not a silent bot_refuse.
func TestBotDispositionGapsFindAnUnlistedEntryPoint(t *testing.T) {
	srv := newTestServer(t)
	patterns, tools := registeredEntryPoints(srv)
	for _, tt := range []struct {
		name            string
		patterns, tools []string
		want            string
	}{
		{"a route", append(slices.Clone(patterns), "GET /v1/dummy-unlisted"), tools, "route GET /v1/dummy-unlisted has no disposition"},
		{"a tool", patterns, append(slices.Clone(tools), "dummy_unlisted"), "tool dummy_unlisted has no disposition"},
		{"a stale row", slices.DeleteFunc(slices.Clone(patterns), func(p string) bool { return p == "GET /v1/bots/me" }), tools,
			"route disposition GET /v1/bots/me names nothing registered"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if gaps := botDispositionGaps(tt.patterns, tt.tools); !slices.Contains(gaps, tt.want) {
				t.Fatalf("gaps = %v, want %q among them", gaps, tt.want)
			}
		})
	}
}

// The dispositions, walking the registries: an enabled bot is refused every
// bot_refuse route and tool with bot_route, audited, and is not refused an
// open one; a disabled bot is refused every route, /mcp itself (initialize
// and tools/list included) and every tool with bot_disabled, audited.
func TestBotDispositionsWalkTheRegistries(t *testing.T) {
	for _, tt := range []struct {
		name    string
		enabled bool
		code    string
	}{
		{"enabled", true, schema.ErrorCodeBotRoute},
		{"disabled", false, schema.ErrorCodeBotDisabled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newBotFixture(t)
			f.profile(t, tt.enabled)
			walked := 0
			for _, rt := range f.srv.routes {
				if rt.access == accessExempt {
					continue
				}
				exp, ok := routeExpectations[rt.pattern]
				if !ok {
					t.Fatalf("%s has no routeExpectations entry", rt.pattern)
				}
				walked++
				rec := f.do(t, routeMethod(rt.pattern), exp.path, f.helperTok, exp.body)
				refused := !tt.enabled || botRouteDispositions[rt.pattern] == botRefuse
				code := botErrCode(rec)
				switch {
				case refused && (rec.Code != http.StatusForbidden || code != tt.code):
					t.Errorf("%s = %d %s, want 403 %s", rt.pattern, rec.Code, rec.Body, tt.code)
				case !refused && (code == schema.ErrorCodeBotRoute || code == schema.ErrorCodeBotDisabled):
					t.Errorf("%s = %d %s, want it open to the bot", rt.pattern, rec.Code, rec.Body)
				}
			}
			if walked < 100 {
				t.Fatalf("walked only %d routes", walked)
			}
			denied := map[string]bool{}
			for _, e := range f.audit(t) {
				if e.Action == "access_denied" && e.Actor == fmt.Sprintf("principal:%d", f.helper.ID) && strings.Contains(e.Detail, "reason="+tt.code) {
					denied[e.Subject] = true
				}
			}
			for _, rt := range f.srv.routes {
				refused := rt.access != accessExempt && (!tt.enabled || botRouteDispositions[rt.pattern] == botRefuse)
				if refused && !denied[rt.pattern] {
					t.Errorf("%s: the refusal was not audited", rt.pattern)
				}
			}

			identity := mcpIdentity{principalID: f.helper.ID}
			for tool := range schema.MCPToolCapabilities() {
				scope, serr := f.srv.newAgentScope(context.Background(), identity, tool)
				refused := !tt.enabled || botToolDispositions[tool] == botRefuse
				switch {
				case refused && (scope != nil || serr == nil || serr.Code != tt.code):
					t.Errorf("tool %s: scope %v, refusal %+v, want %s", tool, scope != nil, serr, tt.code)
				case !refused && (serr != nil || scope == nil || !scope.bot):
					t.Errorf("tool %s: refusal %+v, want a bot's scope", tool, serr)
				}
			}
			// And over the wire: a disabled bot is answered nothing at all.
			out, err := mcpCallOutcome(f.srv, f.helperTok, "read_channel", map[string]any{"channel": "general"})
			if err != nil {
				t.Fatal(err)
			}
			want := tt.code
			if !tt.enabled {
				want = "http 403"
			}
			if out.result() != want {
				t.Fatalf("read_channel over /mcp = %s, want %s", out.result(), want)
			}
			if !tt.enabled && !strings.Contains(out.body, schema.ErrorCodeBotDisabled) {
				t.Fatalf("/mcp answered %s, want bot_disabled", out.body)
			}
		})
	}
}

// Every gate-input route is a registered route, and a request through one
// runs inside the bot gate generation: a stamp taken before it no longer
// holds after it, whatever it answered. An edit counts only while some bot
// is profiled.
func TestBotGateInputRoutes(t *testing.T) {
	f := newBotFixture(t)
	for pattern := range botGateInputRoutes {
		if _, ok := f.srv.routeByPattern[pattern]; !ok {
			t.Errorf("gate input %s is not a route", pattern)
		}
	}
	// Each input of the mention rule is listed (security review N3): the
	// bot's name, a root's text and a trigger's existence.
	for _, pattern := range []string{
		"PUT /v1/principals/{id}/name",
		"PUT /v2/channels/{channel}/messages/{message_id}/body",
		"DELETE /v2/channels/{channel}/messages/{message_id}",
		"DELETE /v2/channels/{channel}/messages/{message_id}/own",
	} {
		if botGateInputRoutes[pattern] != botInputWithBots {
			t.Errorf("%s is not a gate input while bots exist", pattern)
		}
	}
	// Each act that lowers the ceiling of a bot's sponsor is listed (issue
	// #3417): the frame gate reads the manifest within it.
	for _, pattern := range []string{
		"PUT /v1/principals/{id}/sponsor",
		"PUT /v1/principals/{id}/role",
		"POST /v1/channels/{channel}/leave",
		"DELETE /v1/channels/{channel}/members/{principal_id}",
		"PUT /v1/channels/{channel}/bans/{principal_id}",
		"POST /v1/principals/{id}/disable",
		"POST /v1/principals/{id}/hide",
		"POST /v1/principals/hide",
		"POST /v1/invites/{id}/disable-joiners",
		"POST /v1/principals/{id}/disable-invitees",
	} {
		if _, ok := botGateInputRoutes[pattern]; !ok {
			t.Errorf("%s can lower a sponsor's ceiling and is not a gate input", pattern)
		}
	}
	// With no profiled bot, a botInputWithBots route moves nothing.
	for pattern, in := range botGateInputRoutes {
		if in != botInputWithBots {
			continue
		}
		exp, ok := routeExpectations[pattern]
		if !ok {
			t.Fatalf("%s has no routeExpectations entry", pattern)
		}
		stamp := f.srv.bots.snapshot()
		f.do(t, routeMethod(pattern), exp.path, f.aliceTok, exp.body)
		if !f.srv.bots.current(stamp) {
			t.Fatalf("%s with no profiled bot moved the generation", pattern)
		}
	}
	f.profile(t, true)
	for pattern, in := range botGateInputRoutes {
		exp, ok := routeExpectations[pattern]
		if !ok {
			t.Fatalf("%s has no routeExpectations entry", pattern)
		}
		t.Run(pattern, func(t *testing.T) {
			stamp := f.srv.bots.snapshot()
			f.do(t, routeMethod(pattern), exp.path, f.rootTok, exp.body)
			if f.srv.bots.current(stamp) {
				t.Fatalf("%s (%d) left the generation where it was", pattern, in)
			}
		})
	}
}

// The context route (design §2.2(4)): bot-only, and every refusal of the
// list, audited.
func TestBotContextRoute(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t)
	early := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "earlier talk"})
	trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper what was said?"})
	plain := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "no mention here"})

	t.Run("a person is refused before any lookup", func(t *testing.T) {
		for _, path := range []string{
			fmt.Sprintf("/v2/channels/general/messages/%d/context?revision=1", trigger.ID),
			"/v2/channels/never-was/messages/1/context?revision=1",
		} {
			rec := w.do(t, http.MethodGet, path, w.aliceTok, "")
			assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
		}
	})
	t.Run("another agent is refused", func(t *testing.T) {
		rec := w.do(t, http.MethodGet, fmt.Sprintf("/v2/channels/general/messages/%d/context?revision=1", trigger.ID), w.botTok, "")
		assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
	})
	t.Run("the id of another channel is refused", func(t *testing.T) {
		rec := w.context(t, trigger.ID, fmt.Sprintf("revision=%d&channel_id=999999", w.rev))
		assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeChannelMismatch)
	})
	t.Run("the trigger and the context before it", func(t *testing.T) {
		rec := w.context(t, trigger.ID, fmt.Sprintf("revision=%d&limit=5", w.rev))
		if rec.Code != http.StatusOK {
			t.Fatalf("= %d %s", rec.Code, rec.Body)
		}
		var doc schema.MessageContextV1
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if err := doc.Validate(); err != nil {
			t.Fatal(err)
		}
		if doc.Trigger.ID != trigger.ID {
			t.Fatalf("trigger %d, want %d", doc.Trigger.ID, trigger.ID)
		}
		ids := []int64{}
		for _, m := range doc.Messages {
			ids = append(ids, m.ID)
		}
		if !slices.Contains(ids, early.ID) || slices.Contains(ids, plain.ID) || slices.Contains(ids, trigger.ID) {
			t.Fatalf("context ids %v: want %d before the trigger, and not %d after it", ids, early.ID, plain.ID)
		}
		if _, ok := doc.Authors[fmt.Sprint(w.alice.ID)]; !ok {
			t.Fatalf("authors %v lack alice", doc.Authors)
		}
	})
	t.Run("limit=0 is the trigger alone", func(t *testing.T) {
		rec := w.context(t, trigger.ID, fmt.Sprintf("revision=%d&limit=0", w.rev))
		var doc schema.MessageContextV1
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || rec.Code != http.StatusOK || len(doc.Messages) != 0 {
			t.Fatalf("= %d %s", rec.Code, rec.Body)
		}
	})

	for _, tt := range []struct {
		name   string
		id     int64
		query  string
		status int
		code   string
		reason string
	}{
		{"a stale revision", trigger.ID, fmt.Sprintf("revision=%d", w.rev+1), http.StatusConflict, schema.ErrorCodeBotProfileChanged, schema.ErrorCodeBotProfileChanged},
		{"a message that does not invoke", plain.ID, fmt.Sprintf("revision=%d", w.rev), http.StatusConflict, schema.ErrorCodeBotNotInvoked, schema.ErrorCodeBotNotInvoked},
		{"no such message", 99999, fmt.Sprintf("revision=%d", w.rev), http.StatusNotFound, schema.ErrorCodeMessageNotFound, schema.ErrorCodeMessageNotFound},
		{"no revision", trigger.ID, "", http.StatusBadRequest, "invalid_request", ""},
		{"a limit over 50", trigger.ID, fmt.Sprintf("revision=%d&limit=51", w.rev), http.StatusBadRequest, "invalid_request", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := w.context(t, tt.id, tt.query)
			assertErrorBody(t, rec, tt.status, tt.code)
			if tt.reason != "" && !w.denied(t, tt.reason) {
				t.Fatalf("the refusal %s was not audited", tt.reason)
			}
		})
	}

	t.Run("the author left", func(t *testing.T) {
		w := newBotWorld(t)
		trigger := w.post(t, w.carolTok, schema.PostMessageRequestV2{Body: "@helper hello"})
		if _, err := w.srv.store.RemoveChannelMember(ctx, "system", w.general.ID, w.carol.ID); err != nil {
			t.Fatal(err)
		}
		assertErrorBody(t, w.context(t, trigger.ID, fmt.Sprintf("revision=%d", w.rev)), http.StatusConflict, schema.ErrorCodeBotInvokerGone)
		if !w.denied(t, schema.ErrorCodeBotInvokerGone) {
			t.Fatal("not audited")
		}
	})
	t.Run("the trigger removed", func(t *testing.T) {
		w := newBotWorld(t)
		trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper hello"})
		if rec := w.do(t, http.MethodDelete, fmt.Sprintf("/v2/channels/general/messages/%d/own", trigger.ID), w.aliceTok, ""); rec.Code/100 != 2 {
			t.Fatalf("remove = %d %s", rec.Code, rec.Body)
		}
		assertErrorBody(t, w.context(t, trigger.ID, fmt.Sprintf("revision=%d", w.rev)), http.StatusNotFound, schema.ErrorCodeMessageNotFound)
	})
	t.Run("the policy turned off", func(t *testing.T) {
		w := newBotWorld(t)
		trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper hello"})
		if rec := w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, `{"bots":"off"}`); rec.Code != http.StatusOK {
			t.Fatalf("policy = %d %s", rec.Code, rec.Body)
		}
		assertErrorBody(t, w.context(t, trigger.ID, fmt.Sprintf("revision=%d", w.rev)), http.StatusConflict, schema.ErrorCodeBotNotInvoked)
		if !w.denied(t, schema.ErrorCodeBotPolicyOff) {
			t.Fatal("not audited bot_policy_off")
		}
	})
	t.Run("disabled", func(t *testing.T) {
		w := newBotWorld(t)
		trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper hello"})
		w.profile(t, false)
		assertErrorBody(t, w.context(t, trigger.ID, "revision=1"), http.StatusForbidden, schema.ErrorCodeBotDisabled)
	})
	t.Run("hosted", func(t *testing.T) {
		w := newBotWorld(t)
		trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper hello"})
		hosted := botTestProfile(true)
		hosted.ProviderLocality = schema.BotLocalityHosted
		hosted.ProviderEndpoint = "https://api.example.com"
		hosted.ProviderRetention = "kept 30 days"
		res, err := w.srv.store.PutBotProfile(ctx, "system", w.helper.ID, hosted, w.srv.now())
		if err != nil {
			t.Fatal(err)
		}
		assertErrorBody(t, w.context(t, trigger.ID, fmt.Sprintf("revision=%d", res.Profile.Revision)), http.StatusForbidden, schema.ErrorCodeBotHostedUnavailable)
		w.rev = res.Profile.Revision
		assertErrorBody(t, w.reply(t, trigger.ID, "an answer"), http.StatusForbidden, schema.ErrorCodeBotHostedUnavailable)
		if !w.denied(t, schema.ErrorCodeBotHostedUnavailable) {
			t.Fatal("not audited")
		}
	})
}

// A channel the bot is not in answers as one that does not exist (issue
// #3417): the same status, body and headers (but the request id, which is
// random for each request), at the context route, the post and the socket,
// whatever the channel's visibility, the bot's manifest or its locality, and
// however often it asks. The trail alone tells them apart: a channel that
// exists leaves a not_a_member row, an unknown name none.
func TestBotUnknownAndForeignChannelAlike(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name       string
		visibility schema.ChannelVisibility
		granted    bool
		hosted     bool
	}{
		{"private, no grant", schema.ChannelPrivate, false, false},
		{"private, a grant", schema.ChannelPrivate, true, false},
		{"public, no grant", schema.ChannelPublic, false, false},
		{"public, a grant", schema.ChannelPublic, true, false},
		{"private, a hosted bot", schema.ChannelPrivate, false, true},
		{"private, a hosted bot with a grant", schema.ChannelPrivate, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newBotWorld(t)
			other, err := w.srv.store.CreateChannelV1(ctx, store.ChannelCreate{CallerID: w.root.ID, Name: "elsewhere", Visibility: tt.visibility}, w.srv.now())
			if err != nil {
				t.Fatal(err)
			}
			trigger, err := w.srv.store.InsertMessageV1(ctx, other.ID, w.root.ID, "@helper hello", nil, store.PostingAuthenticated)
			if err != nil {
				t.Fatal(err)
			}
			manifest := botTestManifest(w.general.ID)
			if tt.granted {
				manifest = botTestManifest(w.general.ID, other.ID)
			}
			// One read a minute: a refused request must spend nothing, or the
			// second one would be answered 429 in one case and not the other.
			manifest.RateLimits = append(manifest.RateLimits, schema.RateLimit{Capability: schema.CapabilityMessagesRead, Max: 1, WindowSeconds: 60})
			if _, _, err := w.srv.store.PutAgentManifest(ctx, "system", w.helper.ID, manifest); err != nil {
				t.Fatal(err)
			}
			if tt.hosted {
				hosted := botTestProfile(true)
				hosted.ProviderLocality = schema.BotLocalityHosted
				hosted.ProviderEndpoint = "https://api.example.com"
				hosted.ProviderRetention = "kept 30 days"
				res, err := w.srv.store.PutBotProfile(ctx, "system", w.helper.ID, hosted, w.srv.now())
				if err != nil {
					t.Fatal(err)
				}
				w.rev = res.Profile.Revision
			}
			ask := map[string]func(channel string) *httptest.ResponseRecorder{
				"context": func(channel string) *httptest.ResponseRecorder {
					return w.do(t, http.MethodGet, fmt.Sprintf("/v2/channels/%s/messages/%d/context?revision=%d", channel, trigger.ID, w.rev), w.helperTok, "")
				},
				"post": func(channel string) *httptest.ResponseRecorder {
					return w.do(t, http.MethodPost, "/v2/channels/"+channel+"/messages", w.helperTok,
						inviteJSON(t, schema.PostMessageRequestV2{Body: "an answer", InReplyTo: trigger.ID, BotRevision: w.rev}))
				},
				"socket": func(channel string) *httptest.ResponseRecorder {
					return w.do(t, http.MethodGet, "/v2/ws?resume=1&channel="+channel, w.helperTok, "")
				},
			}
			unknown := map[string]*httptest.ResponseRecorder{}
			headers := func(rec *httptest.ResponseRecorder) http.Header {
				h := rec.Header().Clone()
				h.Del("X-Request-Id")
				return h
			}
			for route, do := range ask {
				unknown[route] = do("never-was")
				assertErrorBody(t, unknown[route], http.StatusNotFound, "channel_not_found")
			}
			if w.denied(t, denyNotMember) {
				t.Error("an unknown name left a not_a_member row")
			}
			for route, do := range ask {
				want := unknown[route]
				for i := range 2 {
					got := do("elsewhere")
					if got.Code != want.Code || got.Body.String() != want.Body.String() || !maps.EqualFunc(headers(got), headers(want), slices.Equal) {
						t.Errorf("%s, request %d: a channel the bot is not in = %d %v %s, an unknown one = %d %v %s", route, i+1,
							got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
					}
				}
			}
			if !w.denied(t, denyNotMember) {
				t.Error("the refusals were not audited not_a_member")
			}
		})
	}
}

// In a channel the bot is in, a read grant it lacks, or one its sponsor's
// ceiling suspends, is 403 forbidden at the context route and the post,
// and the bot is told no more (issue #3417): the audit row alone says which.
// The ceiling's refusal is the same whether the sponsor's membership ended
// before the request or between the route's check and the store's.
func TestBotReadGrantRefusals(t *testing.T) {
	ctx := context.Background()
	unsponsor := func(t *testing.T, w *botWorld, sponsor store.Principal) {
		t.Helper()
		if _, err := w.srv.store.RemoveChannelMember(ctx, "system", w.general.ID, sponsor.ID); err != nil {
			t.Error(err)
		}
	}
	for _, tt := range []struct {
		name   string
		change func(t *testing.T, w *botWorld, sponsor store.Principal)
		reason string
	}{
		{"no read grant", func(t *testing.T, w *botWorld, _ store.Principal) {
			m := botTestManifest(w.general.ID)
			m.Channels[0].Permissions = []schema.ChannelPermission{schema.ChannelPermissionPost}
			if _, _, err := w.srv.store.PutAgentManifest(ctx, "system", w.helper.ID, m); err != nil {
				t.Fatal(err)
			}
		}, denyChannelPermission},
		{"suspended before the request", unsponsor, schema.AccessDeniedReasonSponsorCeiling},
		{"suspended after the route's check", func(t *testing.T, w *botWorld, sponsor store.Principal) {
			w.srv.afterAgentGate = func(int64) { unsponsor(t, w, sponsor) }
		}, schema.AccessDeniedReasonSponsorCeiling},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, route := range []string{"context", "post"} {
				w := newBotWorld(t)
				sponsor := w.sponsoredByOperator(t)
				trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper hello"})
				query := fmt.Sprintf("revision=%d", w.rev)
				if rec := w.context(t, trigger.ID, query); rec.Code != http.StatusOK {
					t.Fatalf("context before the change = %d %s", rec.Code, rec.Body)
				}
				tt.change(t, w, sponsor)
				var rec *httptest.ResponseRecorder
				if route == "context" {
					rec = w.context(t, trigger.ID, query)
				} else {
					rec = w.reply(t, trigger.ID, "an answer")
				}
				assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
				if got := decodeBody[schema.Error](t, rec); got.Message != errForbidden.Message {
					t.Errorf("%s: the refusal says %q, want %q", route, got.Message, errForbidden.Message)
				}
				if !w.denied(t, tt.reason) {
					t.Errorf("%s: the refusal was not audited %s", route, tt.reason)
				}
			}
		})
	}
}

// The context holds only messages in the trigger's scope that the bot and
// the trigger's author can both see: a public trigger's context holds no
// whisper; a whisper's holds only whispers to the same set; a guest's
// holds nothing from before her admission.
func TestBotContextScopes(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t)
	public := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "public talk"})
	same := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "between us", Audience: w.whisper(w.alice.ID, w.helper.ID)})
	other := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "carol too", Audience: w.whisper(w.alice.ID, w.helper.ID, w.carol.ID)})
	notBot := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "not the bot", Audience: w.whisper(w.alice.ID, w.carol.ID)})
	pubTrigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper summarise"})
	whisperTrigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "summarise", Audience: w.whisper(w.alice.ID, w.helper.ID)})

	contextIDs := func(t *testing.T, trigger int64) []int64 {
		t.Helper()
		rec := w.context(t, trigger, fmt.Sprintf("revision=%d&limit=50", w.rev))
		if rec.Code != http.StatusOK {
			t.Fatalf("context = %d %s", rec.Code, rec.Body)
		}
		var doc schema.MessageContextV1
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		ids := []int64{}
		for _, m := range doc.Messages {
			ids = append(ids, m.ID)
		}
		return ids
	}
	for _, tt := range []struct {
		name     string
		trigger  int64
		want     []int64
		excluded []int64
	}{
		{"public", pubTrigger.ID, []int64{public.ID}, []int64{same.ID, other.ID, notBot.ID}},
		{"whisper", whisperTrigger.ID, []int64{same.ID}, []int64{public.ID, other.ID, notBot.ID, pubTrigger.ID}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ids := contextIDs(t, tt.trigger)
			for _, id := range tt.want {
				if !slices.Contains(ids, id) {
					t.Errorf("context %v lacks %d", ids, id)
				}
			}
			for _, id := range tt.excluded {
				if slices.Contains(ids, id) {
					t.Errorf("context %v holds %d", ids, id)
				}
			}
		})
	}
	t.Run("a bounded guest", func(t *testing.T) {
		g, err := w.srv.store.CreateGuest(ctx, "system", store.NewGuest{Label: "late", Origin: schema.GuestOriginAddress,
			Channels: []int64{w.general.ID}, Idle: time.Hour, Absolute: 24 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		trigger := w.post(t, g.Token, schema.PostMessageRequestV2{Body: "@helper what did I miss?"})
		ids := contextIDs(t, trigger.ID)
		for _, id := range []int64{public.ID, pubTrigger.ID} {
			if slices.Contains(ids, id) {
				t.Errorf("a guest's context %v holds %d, from before her admission", ids, id)
			}
		}
	})
}

// The bot's bound writes over REST (design §2.2(5)): a reply names its
// trigger and the revision, is a thread reply on the trigger's effective
// root, and is one per trigger; every refusal stores nothing.
func TestBotReplyWrites(t *testing.T) {
	w := newBotWorld(t)
	root := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper a thread"})
	inThread := w.post(t, w.carolTok, schema.PostMessageRequestV2{Body: "and a reply", ThreadRootID: root.ID})
	plain := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "no mention"})

	count := func(t *testing.T) int {
		t.Helper()
		n, err := w.srv.store.CountMessages(context.Background(), w.general.ID)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, tt := range []struct {
		name   string
		tok    string
		req    schema.PostMessageRequestV2
		status int
		code   string
	}{
		{"no trigger", w.helperTok, schema.PostMessageRequestV2{Body: "x"}, http.StatusBadRequest, "invalid_request"},
		{"a person naming a trigger", w.aliceTok, schema.PostMessageRequestV2{Body: "x", InReplyTo: root.ID, BotRevision: w.rev}, http.StatusBadRequest, "invalid_request"},
		{"another agent naming a trigger", w.botTok, schema.PostMessageRequestV2{Body: "x", InReplyTo: root.ID, BotRevision: w.rev}, http.StatusBadRequest, "invalid_request"},
		{"a stale revision", w.helperTok, schema.PostMessageRequestV2{Body: "x", InReplyTo: root.ID, BotRevision: w.rev + 1}, http.StatusConflict, schema.ErrorCodeBotProfileChanged},
		{"not invoked", w.helperTok, schema.PostMessageRequestV2{Body: "x", InReplyTo: plain.ID, BotRevision: w.rev}, http.StatusConflict, schema.ErrorCodeBotNotInvoked},
		{"an audience", w.helperTok, schema.PostMessageRequestV2{Body: "x", InReplyTo: root.ID, BotRevision: w.rev, Audience: w.whisper(w.alice.ID, w.helper.ID)}, http.StatusConflict, schema.ErrorCodeBotAudience},
		{"a payload", w.helperTok, schema.PostMessageRequestV2{Body: "x", InReplyTo: root.ID, BotRevision: w.rev, Payload: &schema.Payload{Schema: "conch.test.v1", Data: json.RawMessage(`{}`)}}, http.StatusBadRequest, "invalid_request"},
		{"another thread", w.helperTok, schema.PostMessageRequestV2{Body: "x", InReplyTo: inThread.ID, BotRevision: w.rev, ThreadRootID: plain.ID}, http.StatusConflict, schema.ErrorCodeBotAudience},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := count(t)
			rec := w.do(t, http.MethodPost, "/v2/channels/general/messages", tt.tok, inviteJSON(t, tt.req))
			assertErrorBody(t, rec, tt.status, tt.code)
			if n := count(t); n != before {
				t.Fatalf("a refused post stored %d messages", n-before)
			}
		})
	}

	t.Run("a reply in the trigger's thread, once", func(t *testing.T) {
		rec := w.reply(t, inThread.ID, "an answer")
		if rec.Code != http.StatusCreated {
			t.Fatalf("= %d %s", rec.Code, rec.Body)
		}
		var out schema.PostMessageResponseV2
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Message.ThreadRootID != root.ID || out.Message.Audience != nil {
			t.Fatalf("reply %+v, want a channel-wide reply in thread %d", out.Message, root.ID)
		}
		assertErrorBody(t, w.reply(t, inThread.ID, "again"), http.StatusConflict, schema.ErrorCodeBotAlreadyReplied)
		if !w.denied(t, schema.ErrorCodeBotAlreadyReplied) {
			t.Fatal("not audited")
		}
	})
	t.Run("a reply to a root is in its thread", func(t *testing.T) {
		rec := w.reply(t, root.ID, "on the root")
		var out schema.PostMessageResponseV2
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusCreated || out.Message.ThreadRootID != root.ID {
			t.Fatalf("= %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("over MCP, the same answers", func(t *testing.T) {
		trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper over mcp"})
		for _, tt := range []struct {
			name string
			args map[string]any
			want string
		}{
			{"no trigger", map[string]any{"channel": "general", "body": "x"}, "invalid_request"},
			{"not invoked", map[string]any{"channel": "general", "body": "x", "in_reply_to": plain.ID, "bot_revision": w.rev}, schema.ErrorCodeBotNotInvoked},
			{"answered", map[string]any{"channel": "general", "body": "x", "in_reply_to": trigger.ID, "bot_revision": w.rev}, "ok"},
			{"twice", map[string]any{"channel": "general", "body": "x", "in_reply_to": trigger.ID, "bot_revision": w.rev}, schema.ErrorCodeBotAlreadyReplied},
		} {
			out, err := mcpCallOutcome(w.srv, w.helperTok, "post_message", tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if out.result() != tt.want {
				t.Errorf("%s: post_message = %s (%s), want %s", tt.name, out.result(), out.body, tt.want)
			}
		}
		// Another agent naming a trigger is refused, as over REST.
		out, err := mcpCallOutcome(w.srv, w.botTok, "post_message", map[string]any{"channel": "general", "body": "x", "in_reply_to": trigger.ID, "bot_revision": w.rev})
		if err != nil || out.result() != "invalid_request" {
			t.Fatalf("another agent = %s, %v", out.result(), err)
		}
	})
}

// A whisper trigger's reply goes to the trigger's recipients still in the
// channel, not the root's: carol, absent when the trigger was posted and
// back since, is sent nothing and reads nothing of it.
func TestBotWhisperReplyRecipients(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t)
	root := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "the three of us", Audience: w.whisper(w.alice.ID, w.carol.ID, w.helper.ID)})
	if _, err := w.srv.store.RemoveChannelMember(ctx, "system", w.general.ID, w.carol.ID); err != nil {
		t.Fatal(err)
	}
	trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "while carol is away", ThreadRootID: root.ID})
	if _, err := w.srv.store.AddChannelMember(ctx, "system", w.general.ID, w.carol.ID, 0); err != nil {
		t.Fatal(err)
	}
	base := wsTestServer(t, w.srv)
	carolSock := dialBot(t, base+"/v2/ws?channel=general", w.carolTok)
	carolFrames := readFrames(carolSock)

	rec := w.reply(t, trigger.ID, "for alice only")
	if rec.Code != http.StatusCreated {
		t.Fatalf("reply = %d %s", rec.Code, rec.Body)
	}
	var out schema.PostMessageResponseV2
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Message.Audience == nil || out.Message.ThreadRootID != root.ID {
		t.Fatalf("reply %+v, want a whisper in thread %d", out.Message, root.ID)
	}
	// A marker after it: carol's socket is sent the marker and not the
	// reply.
	marker := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "marker"})
	for m := range carolFrames {
		if m.ID == out.Message.ID {
			t.Fatal("carol's socket was sent the reply")
		}
		if m.ID == marker.ID {
			break
		}
	}
	for _, path := range []string{"/v2/channels/general/messages?limit=100", fmt.Sprintf("/v2/channels/general/messages?thread_root_id=%d&limit=100", root.ID)} {
		rec := w.do(t, http.MethodGet, path, w.carolTok, "")
		if strings.Contains(rec.Body.String(), "for alice only") {
			t.Fatalf("%s shows carol the reply: %s", path, rec.Body)
		}
	}
	rec = w.do(t, http.MethodGet, "/v2/notifications/pending", w.carolTok, "")
	if strings.Contains(rec.Body.String(), "for alice only") || strings.Contains(rec.Body.String(), fmt.Sprintf(`"message_id":%d`, out.Message.ID)) {
		t.Fatalf("carol's notifications show the reply: %s", rec.Body)
	}
	// Alice reads it.
	rec = w.do(t, http.MethodGet, "/v2/channels/general/messages?limit=100", w.aliceTok, "")
	if !strings.Contains(rec.Body.String(), "for alice only") {
		t.Fatalf("alice does not read the reply: %s", rec.Body)
	}
}

// Security review S2: the write grant is re-read inside the reply's
// transaction. A manifest write that revokes it, committed after the
// handler's check and before the transaction (the beforeReply hook), stores
// no reply: 403, audited as a channel-permission refusal.
func TestBotReplyGrantRevokedBeforeWrite(t *testing.T) {
	for _, tt := range []struct {
		name    string
		whisper bool
		revoke  func(m *schema.PutAgentManifestRequestV1)
	}{
		{"post revoked in the channel", false, func(m *schema.PutAgentManifestRequestV1) {
			m.Channels[0].Permissions = slices.DeleteFunc(m.Channels[0].Permissions, func(p schema.ChannelPermission) bool {
				return p == schema.ChannelPermissionPost
			})
		}},
		{"whisper revoked, whisper trigger", true, func(m *schema.PutAgentManifestRequestV1) {
			m.Channels[0].Permissions = slices.DeleteFunc(m.Channels[0].Permissions, func(p schema.ChannelPermission) bool {
				return p == schema.ChannelPermissionWhisper
			})
		}},
		{"messages.post revoked", false, func(m *schema.PutAgentManifestRequestV1) {
			m.Capabilities = slices.DeleteFunc(m.Capabilities, func(c schema.Capability) bool {
				return c == schema.CapabilityMessagesPost
			})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			w := newBotWorld(t)
			req := schema.PostMessageRequestV2{Body: "@helper answer me"}
			if tt.whisper {
				req = schema.PostMessageRequestV2{Body: "answer me", Audience: w.whisper(w.alice.ID, w.helper.ID)}
			}
			trigger := w.post(t, w.aliceTok, req)
			before, err := w.srv.store.CountMessages(ctx, w.general.ID)
			if err != nil {
				t.Fatal(err)
			}
			ran := false
			w.srv.botHooks.beforeReply = func(id int64) {
				if id != trigger.ID {
					return
				}
				ran = true
				m := botTestManifest(w.general.ID)
				m.Channels[0].Permissions = append(m.Channels[0].Permissions, schema.ChannelPermissionWhisper)
				tt.revoke(&m)
				if _, _, err := w.srv.store.PutAgentManifest(ctx, "system", w.helper.ID, m); err != nil {
					t.Error(err)
				}
			}
			assertErrorBody(t, w.reply(t, trigger.ID, "too late"), http.StatusForbidden, "forbidden")
			if !ran {
				t.Fatal("the revocation never ran between the check and the write")
			}
			after, err := w.srv.store.CountMessages(ctx, w.general.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("the refused reply stored %d messages", after-before)
			}
			if !w.denied(t, denyChannelPermission) {
				t.Fatal("the refusal was not audited")
			}
		})
	}
}

// Runs are bound like replies: start_run names the trigger and the revision
// and is one per trigger; update_run and post_activity are refused once the
// trigger stops passing the gate, so a bot the channel turned off cannot
// publish an outcome.
func TestBotRunsAreBound(t *testing.T) {
	w := newBotWorld(t)
	trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper do it"})
	rec := w.do(t, http.MethodPost, "/v1/sessions", w.helperTok, `{"client":"c"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("session = %d %s", rec.Code, rec.Body)
	}
	var sess schema.SessionV1
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil {
		t.Fatal(err)
	}
	start := func(req schema.CreateRunRequestV1) *httptest.ResponseRecorder {
		return w.do(t, http.MethodPost, fmt.Sprintf("/v1/sessions/%d/runs", sess.ID), w.helperTok, inviteJSON(t, req))
	}
	assertErrorBody(t, start(schema.CreateRunRequestV1{Channel: "general", Task: "t"}), http.StatusBadRequest, "invalid_request")
	assertErrorBody(t, start(schema.CreateRunRequestV1{Channel: "general", Task: "t", MessageID: trigger.ID, BotRevision: w.rev + 1}), http.StatusConflict, schema.ErrorCodeBotProfileChanged)
	rec = start(schema.CreateRunRequestV1{Channel: "general", Task: "t", MessageID: trigger.ID, BotRevision: w.rev})
	if rec.Code != http.StatusCreated {
		t.Fatalf("start = %d %s", rec.Code, rec.Body)
	}
	var run schema.RunV1
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	assertErrorBody(t, start(schema.CreateRunRequestV1{Channel: "general", Task: "t", MessageID: trigger.ID, BotRevision: w.rev}), http.StatusConflict, schema.ErrorCodeBotAlreadyReplied)
	// Another agent's run names no revision.
	if rec := w.do(t, http.MethodPost, "/v1/sessions", w.botTok, `{"client":"c"}`); rec.Code == http.StatusCreated {
		var other schema.SessionV1
		_ = json.Unmarshal(rec.Body.Bytes(), &other)
		rec := w.do(t, http.MethodPost, fmt.Sprintf("/v1/sessions/%d/runs", other.ID), w.botTok,
			inviteJSON(t, schema.CreateRunRequestV1{Channel: "general", Task: "t", MessageID: trigger.ID, BotRevision: w.rev}))
		assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
	}

	activity := func() *httptest.ResponseRecorder {
		return w.do(t, http.MethodPost, fmt.Sprintf("/v1/runs/%d/activity", run.ID), w.helperTok,
			inviteJSON(t, schema.AppendActivityRequestV1{Kind: schema.ActivityKindRunStarted, Summary: "s"}))
	}
	if rec := activity(); rec.Code != http.StatusCreated {
		t.Fatalf("activity = %d %s", rec.Code, rec.Body)
	}
	if rec := w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, `{"bots":"off"}`); rec.Code != http.StatusOK {
		t.Fatalf("policy = %d %s", rec.Code, rec.Body)
	}
	assertErrorBody(t, activity(), http.StatusConflict, schema.ErrorCodeBotNotInvoked)
	rec = w.do(t, http.MethodPost, fmt.Sprintf("/v1/runs/%d/state", run.ID), w.helperTok,
		inviteJSON(t, schema.SetRunStateRequestV1{State: schema.RunStateStarting, Outcome: "leak"}))
	assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeBotNotInvoked)
	if !w.denied(t, schema.ErrorCodeBotPolicyOff) {
		t.Fatal("not audited")
	}
}

// Interventions are cancel-only for a bot, over REST and MCP: a poll lists
// only the cancels on its runs, as BotInterventionV1; any other kind is
// intervention_not_found to ack.
func TestBotInterventionsCancelOnly(t *testing.T) {
	w := newBotWorld(t)
	trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper work"})
	rec := w.do(t, http.MethodPost, "/v1/sessions", w.helperTok, `{"client":"c","interventions":["message","cancel","pause"]}`)
	var sess schema.SessionV1
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("session = %d %s", rec.Code, rec.Body)
	}
	// The session keeps cancel alone of what it declared.
	if len(sess.Interventions) != 1 || sess.Interventions[0] != schema.InterventionKindCancel {
		t.Fatalf("session interventions %v, want [cancel]", sess.Interventions)
	}
	rec = w.do(t, http.MethodPost, fmt.Sprintf("/v1/sessions/%d/runs", sess.ID), w.helperTok,
		inviteJSON(t, schema.CreateRunRequestV1{Channel: "general", Task: "t", MessageID: trigger.ID, BotRevision: w.rev}))
	var run schema.RunV1
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("run = %d %s", rec.Code, rec.Body)
	}
	intervene := func(req schema.CreateInterventionRequestV1) int64 {
		t.Helper()
		rec := w.do(t, http.MethodPost, fmt.Sprintf("/v1/runs/%d/interventions", run.ID), w.aliceTok, inviteJSON(t, req))
		if rec.Code != http.StatusCreated {
			t.Fatalf("intervene = %d %s", rec.Code, rec.Body)
		}
		var iv schema.InterventionV1
		if err := json.Unmarshal(rec.Body.Bytes(), &iv); err != nil {
			t.Fatal(err)
		}
		return iv.ID
	}
	// No other kind can be asked of a bot's run.
	rec = w.do(t, http.MethodPost, fmt.Sprintf("/v1/runs/%d/interventions", run.ID), w.aliceTok,
		inviteJSON(t, schema.CreateInterventionRequestV1{Kind: schema.InterventionKindMessage, Body: "a secret instruction"}))
	assertErrorBody(t, rec, http.StatusConflict, "intervention_unsupported")
	// One there anyway (stored before the narrowing, say) is not listed:
	// the store's TestListSessionCancels holds the poll to cancels.
	cancel := intervene(schema.CreateInterventionRequestV1{Kind: schema.InterventionKindCancel})

	rec = w.do(t, http.MethodGet, fmt.Sprintf("/v1/sessions/%d/interventions", sess.ID), w.helperTok, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "a secret instruction") {
		t.Fatalf("poll = %d %s", rec.Code, rec.Body)
	}
	var list schema.ListBotInterventionsResponseV1
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Interventions) != 1 || list.Interventions[0].ID != cancel || list.Interventions[0].Schema != schema.BotInterventionSchemaV1 {
		t.Fatalf("poll = %s, want the cancel alone", rec.Body)
	}
	ack := func(id int64) *httptest.ResponseRecorder {
		return w.do(t, http.MethodPost, fmt.Sprintf("/v1/interventions/%d/ack", id), w.helperTok, `{"state":"acknowledged"}`)
	}
	assertErrorBody(t, ack(cancel+1000), http.StatusNotFound, "intervention_not_found")
	rec = ack(cancel)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), schema.BotInterventionSchemaV1) {
		t.Fatalf("ack = %d %s", rec.Code, rec.Body)
	}

	// MCP: the same answers.
	out, err := mcpCallOutcome(w.srv, w.helperTok, "poll_interventions", map[string]any{"session_id": sess.ID})
	if err != nil || out.result() != "ok" || strings.Contains(out.body, "a secret instruction") || !strings.Contains(out.body, schema.BotInterventionSchemaV1) {
		t.Fatalf("poll_interventions = %s %s %v", out.result(), out.body, err)
	}
	out, err = mcpCallOutcome(w.srv, w.helperTok, "ack_intervention", map[string]any{"intervention_id": cancel, "state": "applied"})
	if err != nil || out.result() != "ok" || !strings.Contains(out.body, schema.BotInterventionSchemaV1) || strings.Contains(out.body, `"requested_by"`) {
		t.Fatalf("ack_intervention = %s %s %v", out.result(), out.body, err)
	}

	// Security review S1: the reason is free text the channel reads, so an
	// answer is bound like the run's reports. Once the channel turns bots
	// off, an ack is refused, on either front, and the reason is not stored.
	late := intervene(schema.CreateInterventionRequestV1{Kind: schema.InterventionKindCancel})
	if _, err := w.srv.store.PutChannelBotPolicy(context.Background(), "system", w.general.ID,
		schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsOff}, w.srv.now()); err != nil {
		t.Fatal(err)
	}
	rec = w.do(t, http.MethodPost, fmt.Sprintf("/v1/interventions/%d/ack", late), w.helperTok,
		`{"state":"acknowledged","reason":"published after the channel said no"}`)
	assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeBotNotInvoked)
	out, err = mcpCallOutcome(w.srv, w.helperTok, "ack_intervention", map[string]any{
		"intervention_id": late, "state": "applied", "reason": "published after the channel said no"})
	if err != nil || out.result() != schema.ErrorCodeBotNotInvoked {
		t.Fatalf("ack_intervention after off = %s %s %v", out.result(), out.body, err)
	}
	if !w.denied(t, schema.ErrorCodeBotPolicyOff) {
		t.Fatal("the refused ack was not audited")
	}
	rec = w.do(t, http.MethodGet, fmt.Sprintf("/v1/runs/%d/interventions", run.ID), w.aliceTok, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "published after") {
		t.Fatalf("the run's interventions = %d %s, want the reason not stored", rec.Code, rec.Body)
	}
	var stored schema.ListInterventionsResponseV1
	if err := json.Unmarshal(rec.Body.Bytes(), &stored); err != nil {
		t.Fatal(err)
	}
	for _, iv := range stored.Interventions {
		if iv.ID == late && iv.State != schema.InterventionStateRequested {
			t.Fatalf("intervention %d is %s, want it unanswered", late, iv.State)
		}
	}
}

// The channel bot policy route (design §2.5): a channel manager or a holder
// of manage_channels; defaults by visibility; audited; a write drops the
// channel's bots' sockets; an opt-in must name a server bot.
func TestChannelBotPolicyRoute(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t)
	path := "/v1/channels/general/bot-policy"
	t.Run("authz", func(t *testing.T) {
		for _, tt := range []struct {
			name   string
			tok    string
			status int
		}{
			{"owner", w.rootTok, http.StatusOK},
			{"member", w.aliceTok, http.StatusForbidden},
			{"operator not in the channel", w.opTok, http.StatusOK},
			{"stranger", w.strangerTok, http.StatusNotFound},
			{"agent", w.botTok, http.StatusForbidden},
			{"the bot", w.helperTok, http.StatusForbidden},
			{"guest", w.guestTok, http.StatusForbidden},
		} {
			for _, method := range []string{http.MethodGet, http.MethodPut} {
				body := ""
				if method == http.MethodPut {
					body = `{"bots":"self_hosted_only"}`
				}
				rec := w.do(t, method, path, tt.tok, body)
				if rec.Code != tt.status {
					t.Errorf("%s %s = %d %s, want %d", tt.name, method, rec.Code, rec.Body, tt.status)
				}
			}
		}
	})
	t.Run("defaults, write, audit and drop", func(t *testing.T) {
		rec := w.do(t, http.MethodGet, path, w.rootTok, "")
		var got schema.ChannelBotPolicyV1
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Bots != schema.DefaultChannelBotsPolicy(true) {
			t.Fatalf("default = %s", rec.Body)
		}
		base := wsTestServer(t, w.srv)
		sock := dialBot(t, base+"/v2/ws?channel=general&resume=1", w.helperTok)
		rec = w.do(t, http.MethodPut, path, w.rootTok, `{"bots":"any","always_on":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("put = %d %s", rec.Code, rec.Body)
		}
		waitClosed(t, "bot", sock)
		if n := countAction(w.audit(t), schema.AuditActionBotChannelPolicyChanged); n != 1 {
			t.Fatalf("%d policy audit rows, want 1", n)
		}
		after, err := w.srv.store.ChannelBotPolicy(ctx, w.general.ID)
		if err != nil || after.Bots != schema.ChannelBotsAny || !after.AlwaysOn {
			t.Fatalf("stored %+v, %v", after, err)
		}
	})
	t.Run("an opt-in for a principal that is not a bot", func(t *testing.T) {
		body := fmt.Sprintf(`{"bots":"any","hosted_opt_ins":[{"bot_id":%d,"provider_id":"p"}]}`, w.bot.ID)
		assertErrorBody(t, w.do(t, http.MethodPut, path, w.rootTok, body), http.StatusBadRequest, "invalid_request")
	})
}

// SB2 security review notes 1 and 2: a hook is not issued for a profiled
// bot, and the in-transaction hook refusal is audited.
func TestBotHookRefusals(t *testing.T) {
	w := newBotWorld(t)
	rec := w.do(t, http.MethodPost, "/v1/hooks", w.rootTok, fmt.Sprintf(`{"channel":"general","principal":%d}`, w.helper.ID))
	assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeBotRoute)
	found := false
	for _, e := range w.audit(t) {
		if e.Action == "access_denied" && strings.Contains(e.Detail, schema.ErrorCodeBotRoute) {
			found = true
		}
	}
	if !found {
		t.Fatal("the hook refusal was not audited")
	}
	// The in-transaction check: a hook made before the profile, its first
	// check passed, refused by the store, and audited.
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/x", nil)
	req.SetPathValue("channel", "general")
	req = req.WithContext(withCaller(req.Context(), w.helper))
	rec2 := httptest.NewRecorder()
	if _, ok := w.srv.storeAndBroadcastMessage(rec2, req, w.helper.ID, "raced", nil, store.PostingWebhook); ok || rec2.Code != http.StatusNotFound {
		t.Fatalf("raced hook post = %d %s", rec2.Code, rec2.Body)
	}
	if !w.denied(t, schema.ErrorCodeBotRoute) {
		t.Fatal("the in-transaction refusal was not audited")
	}
}
