package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The required-tests matrix of issue #2926 (server-chatbots.md §2.2, §2.4,
// §2.5): every surface a server bot reads or writes through, over every
// scope a trigger can have, under every channel policy, provider locality
// and hosted opt-in.
//
// The matrix is two tables and their cross product, every cell run:
//   - botMatrixStandings: policy x locality x opt-in, all 18, each with the
//     refusal the bot's standing in the channel gives (none, or one that
//     every scope and every surface but the refused routes then shares);
//   - botMatrixScopes: the six scopes, each with what the bot is given when
//     its standing admits it.
//
// The refused routes are the same in every cell: each bot_refuse route and
// tool is refused with bot_route whatever the bot's standing, because the
// route, not the trigger, refuses it. They are walked once per standing.

// botMatrixAnswer is a REST answer: a status and, for a refusal, its code.
type botMatrixAnswer struct {
	status int
	code   string
}

func (a botMatrixAnswer) String() string {
	if a.code == "" {
		return fmt.Sprint(a.status)
	}
	return fmt.Sprintf("%d %s", a.status, a.code)
}

var (
	botMatrixOK       = botMatrixAnswer{http.StatusOK, ""}
	botMatrixCreated  = botMatrixAnswer{http.StatusCreated, ""}
	botMatrixNotFound = botMatrixAnswer{http.StatusNotFound, "message_not_found"}
	botMatrixNotInv   = botMatrixAnswer{http.StatusConflict, schema.ErrorCodeBotNotInvoked}
	botMatrixHosted   = botMatrixAnswer{http.StatusForbidden, schema.ErrorCodeBotHostedUnavailable}
)

type botMatrixOptIn string

const (
	optInPresent botMatrixOptIn = "present"
	optInStale   botMatrixOptIn = "stale_provider_id"
	optInAbsent  botMatrixOptIn = "absent"
)

// botMatrixStanding is one row of policy x locality x opt-in. refusal is
// the answer at the context and post routes for every scope; for a hosted
// bot it is also the socket's admission, which a policy that turns a
// self-hosted bot away is not (that socket is admitted and sent nothing).
type botMatrixStanding struct {
	policy   schema.ChannelBotsPolicy
	locality schema.BotProviderLocality
	optIn    botMatrixOptIn
	refusal  *botMatrixAnswer
}

func (s botMatrixStanding) name() string {
	return fmt.Sprintf("%s/%s/opt_in_%s", s.policy, s.locality, s.optIn)
}

// botMatrixStandings is every policy x locality x opt-in. No combination is
// impossible to write; three facts make most of them answer alike:
//   - an opt-in acts only for a hosted bot under any (design §2.5), so for a
//     self-hosted bot opt-in present, stale and absent are the same row
//     three times, and the matrix checks that they are;
//   - hosted delivery is closed in conchd until SB10 (design §2.5): a hosted
//     bot is refused bot_hosted_unavailable whatever the policy and whatever
//     the channel opted in to, so even any with a current opt-in refuses
//     it. When SB10 opens it, the any/hosted/opt_in_present row becomes the
//     one hosted row that is admitted;
//   - a stale provider_id is one that is not the bot's current one. It can
//     only be written, not left behind: a provider change voids the
//     channel's opt-ins in the same transaction (TestBotProviderChangeVoidsOptIns),
//     so here it is written by hand.
//
// Off turns every bot away, opt-in or not, and is audited bot_policy_off;
// it is answered bot_not_invoked (design §2.2(4)).
var botMatrixStandings = func() []botMatrixStanding {
	notInv, hosted := botMatrixNotInv, botMatrixHosted
	return []botMatrixStanding{
		{schema.ChannelBotsOff, schema.BotLocalitySelfHosted, optInPresent, &notInv},
		{schema.ChannelBotsOff, schema.BotLocalitySelfHosted, optInStale, &notInv},
		{schema.ChannelBotsOff, schema.BotLocalitySelfHosted, optInAbsent, &notInv},
		{schema.ChannelBotsOff, schema.BotLocalityHosted, optInPresent, &hosted},
		{schema.ChannelBotsOff, schema.BotLocalityHosted, optInStale, &hosted},
		{schema.ChannelBotsOff, schema.BotLocalityHosted, optInAbsent, &hosted},
		{schema.ChannelBotsSelfHostedOnly, schema.BotLocalitySelfHosted, optInPresent, nil},
		{schema.ChannelBotsSelfHostedOnly, schema.BotLocalitySelfHosted, optInStale, nil},
		{schema.ChannelBotsSelfHostedOnly, schema.BotLocalitySelfHosted, optInAbsent, nil},
		{schema.ChannelBotsSelfHostedOnly, schema.BotLocalityHosted, optInPresent, &hosted},
		{schema.ChannelBotsSelfHostedOnly, schema.BotLocalityHosted, optInStale, &hosted},
		{schema.ChannelBotsSelfHostedOnly, schema.BotLocalityHosted, optInAbsent, &hosted},
		{schema.ChannelBotsAny, schema.BotLocalitySelfHosted, optInPresent, nil},
		{schema.ChannelBotsAny, schema.BotLocalitySelfHosted, optInStale, nil},
		{schema.ChannelBotsAny, schema.BotLocalitySelfHosted, optInAbsent, nil},
		{schema.ChannelBotsAny, schema.BotLocalityHosted, optInPresent, &hosted}, // closed until SB10
		{schema.ChannelBotsAny, schema.BotLocalityHosted, optInStale, &hosted},
		{schema.ChannelBotsAny, schema.BotLocalityHosted, optInAbsent, &hosted},
	}
}()

// botMatrixScope is one scope: the channel a trigger is posted in, the
// request that posts it, and what an admitted bot is given for it.
type botMatrixScope struct {
	name    string
	channel string
	req     func(m *botMatrixWorld) schema.PostMessageRequestV2
	// delivered: the trigger is a frame, live and in the replay.
	delivered bool
	context   botMatrixAnswer
	post      botMatrixAnswer
}

// botMatrixScopes is every scope. A message the bot cannot read is, to the
// bot, a message that does not exist: a whisper not to it is never a frame,
// and the context and post routes answer it 404, the answer for an id that
// names nothing. A net message invokes no bot by construction (design
// §2.2(1)), even one on a net the bot is a member of and that mentions it:
// it is never a frame, and the bot, which can read it, is answered
// bot_not_invoked.
var botMatrixScopes = []botMatrixScope{
	{"public", "town", func(*botMatrixWorld) schema.PostMessageRequestV2 {
		return schema.PostMessageRequestV2{Body: "@helper in the open"}
	}, true, botMatrixOK, botMatrixCreated},
	{"private", "general", func(*botMatrixWorld) schema.PostMessageRequestV2 {
		return schema.PostMessageRequestV2{Body: "@helper behind the door"}
	}, true, botMatrixOK, botMatrixCreated},
	{"whisper_to_bot", "general", func(m *botMatrixWorld) schema.PostMessageRequestV2 {
		return schema.PostMessageRequestV2{Body: "psst", Audience: m.whisper(m.alice.ID, m.helper.ID)}
	}, true, botMatrixOK, botMatrixCreated},
	{"whisper_not_to_bot", "general", func(m *botMatrixWorld) schema.PostMessageRequestV2 {
		return schema.PostMessageRequestV2{Body: "@helper not you", Audience: m.whisper(m.alice.ID, m.carol.ID)}
	}, false, botMatrixNotFound, botMatrixNotFound},
	{"net", "general", func(m *botMatrixWorld) schema.PostMessageRequestV2 {
		return schema.PostMessageRequestV2{Body: "@helper on the net", Audience: &schema.Audience{Kind: schema.AudienceKindNet, NetID: m.net.ID}}
	}, false, botMatrixNotInv, botMatrixNotInv},
	{"thread", "general", func(m *botMatrixWorld) schema.PostMessageRequestV2 {
		return schema.PostMessageRequestV2{Body: "and another thing", ThreadRootID: m.threadRoot}
	}, true, botMatrixOK, botMatrixCreated},
}

// botMatrixWorld is a botWorld with a public channel, town, beside the
// private #general, a net in #general, a thread whose root mentions the bot,
// and the standing's profile and policy written in both channels.
type botMatrixWorld struct {
	*botWorld
	channels   map[string]store.Channel
	net        store.Net
	threadRoot int64
	swept      chan [2]int64
}

func newBotMatrixWorld(t *testing.T, st botMatrixStanding) *botMatrixWorld {
	t.Helper()
	ctx := context.Background()
	m := &botMatrixWorld{botWorld: newBotWorld(t), swept: make(chan [2]int64, 256)}
	town, err := m.srv.store.CreateChannelV1(ctx, store.ChannelCreate{CallerID: m.root.ID, Name: "town", Visibility: schema.ChannelPublic}, m.srv.now())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{m.alice.ID, m.carol.ID, m.helper.ID} {
		if _, err := m.srv.store.AddChannelMember(ctx, "system", town.ID, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	m.channels = map[string]store.Channel{"general": m.general, "town": town}
	if m.general.Visibility != schema.ChannelPrivate {
		t.Fatalf("#general is %s, want private", m.general.Visibility)
	}
	manifest := botTestManifest(m.general.ID, town.ID)
	for i := range manifest.Channels {
		manifest.Channels[i].Permissions = append(manifest.Channels[i].Permissions, schema.ChannelPermissionWhisper)
	}
	if _, _, err := m.srv.store.PutAgentManifest(ctx, "system", m.helper.ID, manifest); err != nil {
		t.Fatal(err)
	}
	if m.net, err = m.srv.store.CreateNet(ctx, "system", m.general.ID, "ops", m.root.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{m.alice.ID, m.helper.ID} {
		if _, err := m.srv.store.PutNetMember(ctx, "system", m.general.ID, "ops", id, schema.NetRoleMember, m.root.ID); err != nil {
			t.Fatal(err)
		}
	}
	// The root is posted while the policy is still the default, before the
	// cursors start: only the replies in its thread are in the window.
	m.threadRoot = m.post(t, m.aliceTok, schema.PostMessageRequestV2{Body: "@helper start a thread"}).ID

	profile := botTestProfile(true)
	if st.locality == schema.BotLocalityHosted {
		profile.ProviderLocality = schema.BotLocalityHosted
		profile.ProviderEndpoint = "https://api.example.com"
		profile.ProviderRetention = "kept 30 days"
	}
	res, err := m.srv.store.PutBotProfile(ctx, "system", m.helper.ID, profile, m.srv.now())
	if err != nil {
		t.Fatal(err)
	}
	m.rev = res.Profile.Revision
	var optIns []schema.BotHostedOptInV1
	switch st.optIn {
	case optInPresent:
		optIns = []schema.BotHostedOptInV1{{BotID: m.helper.ID, ProviderID: res.Profile.ProviderID}}
	case optInStale:
		const stale = "stale-provider"
		if res.Profile.ProviderID == stale {
			t.Fatal("the stale provider_id is the current one")
		}
		optIns = []schema.BotHostedOptInV1{{BotID: m.helper.ID, ProviderID: stale}}
	}
	for _, ch := range m.channels {
		if _, err := m.srv.store.PutChannelBotPolicy(ctx, "system", ch.ID,
			schema.PutChannelBotPolicyRequestV1{Bots: st.policy, HostedOptIns: optIns}, m.srv.now()); err != nil {
			t.Fatal(err)
		}
		got, err := m.srv.store.ChannelBotPolicy(ctx, ch.ID)
		if err != nil || got.Bots != st.policy || len(got.HostedOptIns) != len(optIns) {
			t.Fatalf("%s policy %+v, %v", ch.Name, got, err)
		}
	}
	m.srv.botSweepInterval = 10 * time.Millisecond
	m.srv.botHooks.swept = func(channelID, cursor int64) {
		select {
		case m.swept <- [2]int64{channelID, cursor}:
		default:
		}
	}
	return m
}

func (m *botMatrixWorld) postIn(t *testing.T, channel string, req schema.PostMessageRequestV2) int64 {
	t.Helper()
	rec := m.do(t, http.MethodPost, "/v2/channels/"+channel+"/messages", m.aliceTok, inviteJSON(t, req))
	if rec.Code != http.StatusCreated {
		t.Fatalf("post %q in %s = %d %s", req.Body, channel, rec.Code, rec.Body)
	}
	var out schema.PostMessageResponseV2
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Message.ID
}

// waitSwept waits for a sweep of channelID that left its cursor at least at
// id: every row up to id has been through the gate, and anything at or below
// it that arrives live is dropped.
func (m *botMatrixWorld) waitSwept(t *testing.T, channelID, id int64) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case s := <-m.swept:
			if s[0] == channelID && s[1] >= id {
				return
			}
		case <-deadline:
			t.Fatalf("no sweep of channel %d reached %d", channelID, id)
		}
	}
}

// framesUntil reads frames up to and including marker, failing if the
// socket closes or the marker never comes.
func framesUntil(t *testing.T, frames <-chan schema.MessageV2, marker int64) map[int64]int {
	t.Helper()
	got := map[int64]int{}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case f, ok := <-frames:
			if !ok {
				t.Fatalf("the socket closed after %v, before the marker %d", got, marker)
			}
			if f.ID == marker {
				return got
			}
			got[f.ID]++
		case <-deadline:
			t.Fatalf("frames %v: the marker %d never came", got, marker)
		}
	}
}

func botMatrixAnswerOf(t *testing.T, status int, body []byte) botMatrixAnswer {
	t.Helper()
	if status < 300 {
		return botMatrixAnswer{status: status}
	}
	var e schema.Error
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("%d %s: %v", status, body, err)
	}
	return botMatrixAnswer{status, e.Code}
}

func TestBotRequiredMatrix(t *testing.T) {
	ctx := context.Background()
	for _, st := range botMatrixStandings {
		t.Run(st.name(), func(t *testing.T) {
			m := newBotMatrixWorld(t, st)
			base := wsTestServer(t, m.srv)
			type posted struct{ replay, live int64 }
			triggers := map[string]posted{}

			// Live frame and replay, one socket a channel. The replay
			// triggers are posted with no socket open, after the cursor
			// starts at the tail; the live ones while the socket is open.
			// Then, once a sweep has gated past them all, a marker: what
			// came before it is everything the bot was given.
			for _, ch := range []string{"general", "town"} {
				c := m.channels[ch]
				epoch, err := m.srv.store.BotMembershipEpoch(ctx, m.helper.ID, c.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := m.srv.store.BotCursorStart(ctx, m.helper.ID, c.ID, epoch, m.srv.now()); err != nil {
					t.Fatal(err)
				}
				for _, sc := range botMatrixScopes {
					if sc.channel == ch {
						triggers[sc.name] = posted{replay: m.postIn(t, ch, sc.req(m))}
					}
				}
				if st.refusal != nil && *st.refusal == botMatrixHosted {
					// Refused at admission: nothing is streamed, live or
					// replayed.
					rec := m.do(t, http.MethodGet, "/v2/ws?channel="+ch+"&resume=1", m.helperTok, "")
					if got := botMatrixAnswerOf(t, rec.Code, rec.Body.Bytes()); got != botMatrixHosted {
						t.Fatalf("%s socket = %s, want %s", ch, got, botMatrixHosted)
					}
					for _, sc := range botMatrixScopes {
						if sc.channel == ch {
							p := triggers[sc.name]
							p.live = m.postIn(t, ch, sc.req(m))
							triggers[sc.name] = p
						}
					}
					continue
				}
				frames := readFrames(dialBot(t, base+"/v2/ws?channel="+ch+"&resume=1", m.helperTok))
				var last int64
				for _, sc := range botMatrixScopes {
					if sc.channel == ch {
						p := triggers[sc.name]
						p.live = m.postIn(t, ch, sc.req(m))
						triggers[sc.name] = p
						last = p.live
					}
				}
				m.waitSwept(t, c.ID, last)
				if st.refusal != nil {
					// Off sends the marker nothing either: let it through,
					// with no drop, so it can mark the end.
					if _, err := m.srv.store.PutChannelBotPolicy(ctx, "system", c.ID,
						schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsSelfHostedOnly}, m.srv.now()); err != nil {
						t.Fatal(err)
					}
				}
				got := framesUntil(t, frames, m.postIn(t, ch, schema.PostMessageRequestV2{Body: "@helper marker"}))
				for _, sc := range botMatrixScopes {
					if sc.channel != ch {
						continue
					}
					want := 0
					if st.refusal == nil && sc.delivered {
						want = 1
					}
					p := triggers[sc.name]
					if got[p.replay] != want {
						t.Errorf("%s replay: the trigger was sent %d times, want %d", sc.name, got[p.replay], want)
					}
					if got[p.live] != want {
						t.Errorf("%s live: the trigger was sent %d times, want %d", sc.name, got[p.live], want)
					}
				}
				if st.refusal != nil {
					if _, err := m.srv.store.PutChannelBotPolicy(ctx, "system", c.ID,
						schema.PutChannelBotPolicyRequestV1{Bots: st.policy}, m.srv.now()); err != nil {
						t.Fatal(err)
					}
				}
			}

			// Context and post, on the live triggers.
			for _, sc := range botMatrixScopes {
				wantCtx, wantPost := sc.context, sc.post
				if st.refusal != nil {
					// The standing is checked before the trigger is read,
					// so even an unreadable trigger is answered the
					// standing's refusal, which says nothing about it.
					wantCtx, wantPost = *st.refusal, *st.refusal
				}
				id := triggers[sc.name].live
				rec := m.do(t, http.MethodGet, fmt.Sprintf("/v2/channels/%s/messages/%d/context?revision=%d&limit=5", sc.channel, id, m.rev), m.helperTok, "")
				if got := botMatrixAnswerOf(t, rec.Code, rec.Body.Bytes()); got != wantCtx {
					t.Errorf("%s context = %s %s, want %s", sc.name, got, rec.Body, wantCtx)
				}
				rec = m.do(t, http.MethodPost, "/v2/channels/"+sc.channel+"/messages", m.helperTok,
					inviteJSON(t, schema.PostMessageRequestV2{Body: "an answer", InReplyTo: id, BotRevision: m.rev}))
				if got := botMatrixAnswerOf(t, rec.Code, rec.Body.Bytes()); got != wantPost {
					t.Errorf("%s post = %s %s, want %s", sc.name, got, rec.Body, wantPost)
				}
			}

			// Each refused route and tool: bot_route in every standing.
			for _, rt := range m.srv.routes {
				if rt.access == accessExempt || botRouteDispositions[rt.pattern] != botRefuse {
					continue
				}
				exp := routeExpectations[rt.pattern]
				rec := m.do(t, routeMethod(rt.pattern), exp.path, m.helperTok, exp.body)
				if rec.Code != http.StatusForbidden || botErrCode(rec) != schema.ErrorCodeBotRoute {
					t.Errorf("%s = %d %s, want 403 bot_route", rt.pattern, rec.Code, rec.Body)
				}
			}
			identity := mcpIdentity{principalID: m.helper.ID}
			for tool := range schema.MCPToolCapabilities() {
				if botToolDispositions[tool] != botRefuse {
					continue
				}
				if scope, serr := m.srv.newAgentScope(ctx, identity, tool); scope != nil || serr == nil || serr.Code != schema.ErrorCodeBotRoute {
					t.Errorf("tool %s: scope %v, refusal %+v, want bot_route", tool, scope != nil, serr)
				}
			}
		})
	}
}
