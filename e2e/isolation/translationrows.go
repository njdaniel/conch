package main

import (
	"net/http"

	"github.com/njdaniel/conch/pkg/schema"
)

// Chat translation (issue #2836, docs/design/chat-translation.md §4.4). The
// harness starts conchd with no translation provider (harness.go passes no
// --translate-url), so these rows pin today's answers:
//
//   - the channel route answers channel_not_found to a caller outside A's
//     channel, byte for byte as for a channel that does not exist. The
//     channel check comes before the provider check, so this row holds
//     whether or not a provider is configured;
//   - the DM route (issue #2838, a row of dmPersonRESTRows in dmrows.go)
//     answers as every DM route does: dm_not_found outside the pair, also to
//     the operator, own_sign_in_required to an act-as credential, forbidden
//     to an agent, each before the provider check;
//   - PUT /v1/translation/settings is refused 403 by the permission gate
//     before the handler runs, provider or not;
//   - the preference and settings reads and the preference write answer 404
//     translation_unavailable to everyone, the same body on every route, so
//     a probe learns only that the feature is off. With a provider they
//     answer the caller's own preference and the server's non-secret
//     settings; those rows would change, and say so.
//
// Isolation with a provider configured (a fake LibreTranslate) is covered
// by internal/server TestTranslationIsolation: non-members (a person, an
// agent and an operator) byte-identical to an unknown channel, whispers,
// nets and their monitors, a guest's history bound and removed messages,
// each item read with the caller's own visibility and nothing of it sent to
// the provider; for direct messages by TestDMTranslationRefusals; and by TestTranslationNoFrameWithoutAccess for the frames.

var translationUnavailable = answer{http.StatusNotFound, schema.ErrorCodeTranslationUnavailable}

// translateProbe asks for a translation of one message of channel ch.
func translateProbe(ch string, messageID int64) probe {
	return post("/v2/channels/"+ch+"/translations", schema.TranslateMessagesRequestV1{
		RequestID: "iso", Target: "en", MessageIDs: []int64{messageID}, Mode: schema.TranslationModeExplicit})
}

// translationRows are the rows of one caller class. prefsNotOwn is the
// preference write's answer for a person whose credential was made by
// another (the route asks for their own sign-in); empty for agents and
// guests, who keep the route.
func translationRows(prefsNotOwn answer) []row {
	return []row{
		{route: "POST /v2/channels/{channel}/translations", what: "asks for a translation in A's channel", pick: aChannel, want: channelNotFound,
			probe: func(_ *world, s subject) probe { return translateProbe(s.name, 1) }},
		{route: "GET /v1/translation/preferences", what: "reads her translation preference (no provider: unavailable)", want: translationUnavailable,
			probe: func(*world, subject) probe { return get("/v1/translation/preferences") }},
		{route: "PUT /v1/translation/preferences", what: "sets her translation preference (no provider: unavailable)", want: translationUnavailable,
			withoutPassword: prefsNotOwn,
			probe: func(*world, subject) probe {
				return put("/v1/translation/preferences", schema.DefaultTranslationPreferences())
			}},
		{route: "GET /v1/translation/settings", what: "reads the translation settings (no provider: unavailable)", want: translationUnavailable,
			probe: func(*world, subject) probe { return get("/v1/translation/settings") }},
		{route: "PUT /v1/translation/settings", what: "turns translation off server-wide as a member", want: operatorOnly,
			probe: func(*world, subject) probe {
				return put("/v1/translation/settings", schema.PutTranslationSettingsRequestV1{Enabled: false})
			}},
	}
}

// translationMatrixRows: B's members.
func translationMatrixRows() []row { return translationRows(personNotOwn) }

// translationAgentRows: B's agent, which keeps the consent route.
func translationAgentRows() []row { return translationRows(answer{}) }

// translationGuestRows: a guest, which keeps the consent route for its own
// acknowledgement.
func translationGuestRows() []row { return translationRows(answer{}) }
