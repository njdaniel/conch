package main

import (
	"net/http"
	"net/url"

	"github.com/njdaniel/conch/pkg/schema"
)

// The profiled-bot read contract (issue #2926, docs/design/server-chatbots.md
// §2.2(4) and §2.5).
//
//   - The context route is a server bot's only: every other caller, a B
//     member, B's manager and B's agent alike, is refused 403 forbidden
//     before the channel or the message is looked up, so A's channel, A's
//     message and a ghost answer the same bytes. No B principal is a server
//     bot; a bot's own reads are decided in internal/server's
//     TestBotContextRoute.
//   - The channel bot policy is the channel-manager class: A's channel is
//     channel_not_found to a member of B and to B's manager, as every
//     channel-manager route answers; an agent is refused as on every
//     channel administration route.

func botContextPath(ch string, m int64) string {
	return "/v2/channels/" + ch + "/messages/" + id(m) + "/context?revision=1"
}

var botPolicyRoutes = []struct {
	route string
	probe func(ch string) probe
}{
	{route: "GET /v1/channels/{channel}/bot-policy",
		probe: func(ch string) probe { return get("/v1/channels/" + ch + "/bot-policy") }},
	{route: "PUT /v1/channels/{channel}/bot-policy",
		probe: func(ch string) probe {
			return put("/v1/channels/"+ch+"/bot-policy", schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsAny})
		}},
}

// botMatrixRows are B's members' rows and B's manager's.
func botMatrixRows() []row {
	botOnly := answer{http.StatusForbidden, "forbidden"}
	const context = "GET /v2/channels/{channel}/messages/{message_id}/context"
	rows := []row{
		{route: context, what: "reads a bot context through A's channel", pick: aChannel, want: botOnly,
			probe: func(w *world, s subject) probe { return get(botContextPath(url.PathEscape(s.name), w.a.root)) }},
		{route: context, what: "reads a bot context for A's message through her own channel", pick: aMessage, want: botOnly,
			probe: func(w *world, s subject) probe { return get(botContextPath(url.PathEscape(w.b.main()), s.id)) }},
		{route: context, what: "reads a bot context for A's message through her own channel, as B's manager", pick: aMessage, manager: true, want: botOnly,
			probe: func(w *world, s subject) probe { return get(botContextPath(url.PathEscape(w.b.main()), s.id)) }},
	}
	for _, r := range botPolicyRoutes {
		rows = append(rows,
			row{route: r.route, what: "reaches the bot policy of A's channel", pick: aChannel, want: channelNotFound,
				probe: func(_ *world, s subject) probe { return r.probe(url.PathEscape(s.name)) }},
			row{route: r.route, what: "reaches the bot policy of A's channel, as B's manager", pick: aChannel, manager: true, want: channelNotFound,
				probe: func(_ *world, s subject) probe { return r.probe(url.PathEscape(s.name)) }},
		)
	}
	return rows
}

// botAgentRows are B's agent's: the context route refuses any caller that is
// not a server bot, and the policy routes refuse an agent, whatever they
// name.
func botAgentRows() []row {
	botOnly := answer{http.StatusForbidden, "forbidden"}
	const context = "GET /v2/channels/{channel}/messages/{message_id}/context"
	rows := []row{
		{route: context, what: "reads a bot context through A's channel as an agent", pick: aChannel, want: botOnly,
			probe: func(w *world, s subject) probe { return get(botContextPath(url.PathEscape(s.name), w.a.root)) }},
		{route: context, what: "reads a bot context for A's message through its own channel as an agent", pick: aMessage, want: botOnly,
			probe: func(w *world, s subject) probe { return get(botContextPath(url.PathEscape(w.b.main()), s.id)) }},
	}
	for _, r := range botPolicyRoutes {
		rows = append(rows, row{route: r.route, what: "reaches the bot policy of A's channel as an agent", pick: aChannel,
			want:  answer{http.StatusForbidden, "forbidden"},
			probe: func(_ *world, s subject) probe { return r.probe(url.PathEscape(s.name)) }})
	}
	return rows
}
