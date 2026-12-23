package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// Notification preferences and the pending feed (issue #1713, Mobile M11-A).
// The routes act on the caller's own credential and read only the caller's
// visible channels and, in v2, eligible DMs. These are "own" rows (a success
// and no marker of A in the body or headers). The world seeds DMs only in A,
// so every summary for B's member must come from one of B's channels.

// allPreferences is the request that makes the feed as wide as it can be.
var allPreferences = schema.PutNotificationPreferencesRequestV1{
	Policy: schema.NotificationPolicyAll, Muted: []int64{}, Preview: true,
}

// channelSettingsAll is a channel settings write that changes something.
var channelSettingsAll = schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelAll, Mute: schema.NotificationMute24h}

// checkChannelSettingsOfB sets the prober's settings on one of B's channels,
// lists them, and requires that the list holds only B's channels and no
// marker of A: ann's settings on A's channel never reach it.
func checkChannelSettingsOfB(w *world, a api) error {
	if err := a.call(http.MethodPatch, "/v1/notifications/channels/"+id(w.b.chanIDs[0]), channelSettingsAll, nil); err != nil {
		return err
	}
	status, body, err := a.do(http.MethodGet, "/v1/notifications/channels", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("the channel settings answered %d %s", status, w.h.redact(string(body)))
	}
	if leaks := w.leaks(body, asked{}); len(leaks) > 0 {
		return fmt.Errorf("the channel settings hold %s", leaks)
	}
	var list schema.ListChannelNotificationsResponseV1
	if err := json.Unmarshal(body, &list); err != nil {
		return fmt.Errorf("the channel settings are not a list: %w", err)
	}
	if err := list.Validate(); err != nil {
		return err
	}
	if len(list.Channels) == 0 {
		return errors.New("the channel settings just written are not listed")
	}
	for _, c := range list.Channels {
		if !slices.Contains(w.b.chanIDs, c.ChannelID) {
			return fmt.Errorf("the channel settings name channel %d, which is not one of B's", c.ChannelID)
		}
	}
	return nil
}

// aPushReg is A's push registration, by id (issue #1714).
func aPushReg(w *world) subject { return subject{kind: "push_registration", name: w.a.pushRegID} }

// pushPath is the path of the registration a subject names; a row asked about
// no subject (the route check) names an id that is not one.
func pushPath(s subject) string {
	if s.name == "" {
		return "/v1/push/registrations/none"
	}
	return "/v1/push/registrations/" + s.name
}

// pushHost is the public IP literal the rows register at: the address check
// needs no lookup for it, and nothing is ever sent there.
const pushHost = "https://93.184.216.34/"

// registerPush has api register a Web Push endpoint at pushHost plus path with
// fresh keys. With mark, the keys are markers of A's.
func (w *world) registerPush(a api, path string, mark bool) (schema.PushRegistrationV1, error) {
	var reg schema.PushRegistrationV1
	req, err := pushRequest(path, func(p256dh, auth string) {
		if mark {
			w.marks.secret("A's push p256dh", p256dh)
			w.marks.secret("A's push auth", auth)
		}
	})
	if err != nil {
		return reg, err
	}
	err = a.call(http.MethodPost, "/v1/push/registrations", req, &reg)
	return reg, err
}

// pushRequest is a Web Push registration request at pushHost plus path, with
// a fresh key pair and secret; keys sees them.
func pushRequest(path string, keys func(p256dh, auth string)) (schema.CreatePushRegistrationRequestV1, error) {
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return schema.CreatePushRegistrationRequestV1{}, err
	}
	authRaw := make([]byte, schema.PushAuthBytes)
	if _, err := rand.Read(authRaw); err != nil {
		return schema.CreatePushRegistrationRequestV1{}, err
	}
	p256dh := base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes())
	auth := base64.RawURLEncoding.EncodeToString(authRaw)
	keys(p256dh, auth)
	return schema.CreatePushRegistrationRequestV1{
		Transport: schema.PushTransportWebPush, Platform: schema.PushPlatformWeb, App: "https://isolation.example",
		Endpoint: pushHost + path, P256DH: p256dh, Auth: auth,
	}, nil
}

// notificationMatrixRows are B's members' rows.
func notificationMatrixRows() []row {
	own := func(route, what string, p func(w *world, s subject) probe) row {
		return row{route: route, what: what, probe: p, own: true}
	}
	return []row{
		own("GET /v1/notifications/preferences", "reads her own sign-in's notification preferences",
			func(*world, subject) probe { return get("/v1/notifications/preferences") }),
		own("PUT /v1/notifications/preferences", "sets her own sign-in's notification preferences",
			func(*world, subject) probe { return put("/v1/notifications/preferences", allPreferences) }),
		{route: "GET /v1/notifications/pending", what: "reads her own pending notifications", own: true, after: checkPendingFeedOfB,
			probe: func(*world, subject) probe { return get("/v1/notifications/pending") }},
		{route: "GET /v2/notifications/pending", what: "reads her own pending notifications, including eligible DMs", own: true, after: checkPendingFeedV2OfB,
			probe: func(*world, subject) probe { return get("/v2/notifications/pending") }},

		// Channel notification settings (issue #1831). The list is the
		// caller's sign-in's own and names only her channels, though ann has
		// settings on A's channel; A's channel is the channel_not_found of
		// one never made (the ghost comparison) for a read and a write; and
		// clearing is 204 whatever channel it names, telling nothing.
		{route: "GET /v1/notifications/channels", what: "lists her own sign-in's channel notification settings", own: true, after: checkChannelSettingsOfB,
			probe: func(*world, subject) probe { return get("/v1/notifications/channels") }},
		{route: "GET /v1/notifications/channels/{channel_id}", what: "reads her notification settings for A's channel", pick: aChannel,
			want:  answer{http.StatusNotFound, "channel_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v1/notifications/channels/" + id(s.id)) }},
		{route: "PATCH /v1/notifications/channels/{channel_id}", what: "sets a notification level for A's channel", pick: aChannel,
			want: answer{http.StatusNotFound, "channel_not_found"},
			probe: func(_ *world, s subject) probe {
				return probe{method: http.MethodPatch, path: "/v1/notifications/channels/" + id(s.id), body: channelSettingsAll}
			}},
		own("DELETE /v1/notifications/channels/{channel_id}", "clears her notification settings for A's channel, which she never had",
			func(w *world, _ subject) probe { return del("/v1/notifications/channels/" + id(aChannel(w).id)) }),

		// Push registrations (issue #1714). The config and the own list
		// answer about the caller alone; a registration is created for her
		// own credential and answered without its target; and A's
		// registration id is the 404 of any id that is not hers: byte for
		// byte the answer to one never issued (the ghost comparison).
		own("GET /v1/push/config", "reads which push transports are on",
			func(*world, subject) probe { return get("/v1/push/config") }),
		own("GET /v1/push/registrations/mine", "lists her own sign-in's push registrations",
			func(*world, subject) probe { return get("/v1/push/registrations/mine") }),
		{route: "POST /v1/push/registrations", what: "registers her own sign-in for push", own: true, inspect: checkOwnPushRegistration,
			probe: func(w *world, _ subject) probe {
				req, err := pushRequest(w.bName("pushep"), func(string, string) {})
				if err != nil {
					panic(err) // crypto/rand failed: nothing sensible can run
				}
				return post("/v1/push/registrations", req)
			}},
		{route: "PUT /v1/push/registrations/{id}", what: "replaces the target of A's push registration", pick: aPushReg,
			want: answer{http.StatusNotFound, "push_registration_not_found"},
			probe: func(w *world, s subject) probe {
				req, err := pushRequest(w.bName("pushep"), func(string, string) {})
				if err != nil {
					panic(err)
				}
				return put(pushPath(s), schema.UpdatePushRegistrationRequestV1(req))
			}},
		{route: "DELETE /v1/push/registrations/{id}", what: "ends A's push registration", pick: aPushReg,
			want:  answer{http.StatusNotFound, "push_registration_not_found"},
			probe: func(_ *world, s subject) probe { return del(pushPath(s)) }},

		// Account notices (issue #2042): the caller's own list, and dismissing
		// one is answered only for her own notice. An id she doesn't hold is
		// 404 notice_not_found, the same answer as A's would be; a row on A's
		// actual notice needs a world with one, and comes with #2043.
		//
		// The operator adds B's agent to B's first channel on standing after
		// bea manages it, so bea, its manager, holds the standing join notice
		// (issue #3158); ola, a plain member of the same channel, holds none,
		// and no one's names anything of A.
		{route: "GET /v1/notices/mine", what: "reads her own account notices", own: true, inspect: checkStandingNotices,
			probe: func(*world, subject) probe { return get("/v1/notices/mine") }},
		{route: "DELETE /v1/notices/mine/{id}", what: "dismisses a notice she does not hold",
			want:  answer{http.StatusNotFound, schema.ErrorCodeNoticeNotFound},
			probe: func(*world, subject) probe { return del("/v1/notices/mine/987654") }},
		// Personal blocks (issue #1832). The list is the caller's own; a
		// block of A's hidden principal is the 404 of an id never issued,
		// byte for byte (the ghost comparison), so a PUT is no probe; and an
		// unblock is 204 whoever it names, telling nothing.
		own("GET /v1/blocks", "reads her own block list",
			func(*world, subject) probe { return get("/v1/blocks") }),
		{route: "PUT /v1/blocks/{principal_id}", what: "blocks A's hidden principal", pick: aHidden,
			want:  answer{http.StatusNotFound, "principal_not_found"},
			probe: func(_ *world, s subject) probe { return put("/v1/blocks/"+id(s.id), nil) }},
		own("DELETE /v1/blocks/{principal_id}", "unblocks A's member, whom she never blocked",
			func(w *world, _ subject) probe { return del("/v1/blocks/" + id(aMember(w).id)) }),
		// Personal voice preferences (issue #2630). The document is the
		// caller's own, and the ids in it are stored as given and never
		// looked up: muting A's hidden principal succeeds exactly as muting
		// an id never issued does, byte for byte with the id set aside (the
		// ghost comparison), so a PUT is no probe. The ghost's request
		// replaces the document, so nothing of A's is left in it. Both
		// routes refuse an operator-made sign-in.
		{route: "GET /v1/voice/preferences", what: "reads her own voice preferences", own: true, inspect: checkOwnVoicePreferences(-1), withoutPassword: personNotOwn,
			probe: func(*world, subject) probe { return get("/v1/voice/preferences") }},
		{route: "PUT /v1/voice/preferences", what: "mutes A's hidden principal for herself", pick: aHidden, own: true, inspect: checkOwnVoicePreferences(1), withoutPassword: personNotOwn,
			probe: func(_ *world, s subject) probe {
				return put("/v1/voice/preferences", schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{{PrincipalID: s.id, VolumePercent: 0}}})
			}},
	}
}

// checkOwnVoicePreferences returns the voice preferences rows' check: the
// answer is exactly the schema's document and validates, and, when entries
// is not negative, holds that many entries, each a mute.
func checkOwnVoicePreferences(entries int) func(*world, api, []byte) error {
	return func(_ *world, _ api, body []byte) error {
		var prefs schema.VoicePreferencesV1
		if err := decodeStrict(body, &prefs); err != nil {
			return err
		}
		if err := prefs.Validate(); err != nil {
			return err
		}
		if entries < 0 {
			return nil
		}
		if len(prefs.Volumes) != entries {
			return fmt.Errorf("the document holds %d entries, want %d: %s", len(prefs.Volumes), entries, body)
		}
		for _, v := range prefs.Volumes {
			if !v.Muted() {
				return fmt.Errorf("the entry sent as a mute was answered at %d percent", v.VolumePercent)
			}
		}
		return nil
	}
}

// checkOwnPushRegistration requires that a registration's answer is a valid
// registration with no part of the target in it.
func checkOwnPushRegistration(_ *world, _ api, body []byte) error {
	var reg schema.PushRegistrationV1
	if err := json.Unmarshal(body, &reg); err != nil {
		return fmt.Errorf("the registration is not one: %w", err)
	}
	if err := reg.Validate(); err != nil {
		return err
	}
	for _, field := range []string{"endpoint", "p256dh", "auth", "token", "provider"} {
		if strings.Contains(string(body), `"`+field+`"`) {
			return fmt.Errorf("the registration answers with its %s", field)
		}
	}
	return nil
}

// checkPendingFeedOfB sets the prober's preferences to everything with text,
// drains the feed, and requires that it holds only B's: every summary in one
// of B's channels, none by one of A's people, and no marker of A in any body.
func checkPendingFeedOfB(w *world, a api) error {
	if err := a.call(http.MethodPut, "/v1/notifications/preferences", allPreferences, nil); err != nil {
		return err
	}
	after := int64(0)
	for range 10 {
		status, body, err := a.do(http.MethodGet, "/v1/notifications/pending?after="+id(after), nil)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("the pending feed answered %d %s", status, w.h.redact(string(body)))
		}
		if leaks := w.leaks(body, asked{}); len(leaks) > 0 {
			return fmt.Errorf("the pending feed holds %s", leaks)
		}
		var page schema.ListPendingNotificationsResponseV1
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("the pending feed is not a page: %w", err)
		}
		if err := page.Validate(); err != nil {
			return err
		}
		for _, s := range page.Summaries {
			if !slices.Contains(w.b.chanIDs, s.ChannelID) {
				return fmt.Errorf("a pending notification (message %d) is in channel %d, which is not one of B's", s.MessageID, s.ChannelID)
			}
			for _, p := range w.a.people {
				if s.AuthorID == p.id {
					return fmt.Errorf("a pending notification (message %d) is by %d, a person of A's", s.MessageID, s.AuthorID)
				}
			}
		}
		if !page.More {
			return nil
		}
		after = page.Cursor
	}
	return fmt.Errorf("the pending feed did not end in ten pages")
}

// checkPendingFeedV2OfB walks the mixed feed with previews enabled. Neither of
// B's probers has received a DM or been rung, so only B's channel summaries
// may appear, and no missed call.
func checkPendingFeedV2OfB(w *world, a api) error {
	if err := a.call(http.MethodPut, "/v1/notifications/preferences", allPreferences, nil); err != nil {
		return err
	}
	const pending = "/v2/notifications/pending"
	var after string
	for range 10 {
		path := pending
		if after != "" {
			path += "?after=" + url.QueryEscape(after)
		}
		status, body, err := a.do(http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("the pending feed answered %d %s", status, w.h.redact(string(body)))
		}
		if leaks := w.leaks(body, asked{}); len(leaks) > 0 {
			return fmt.Errorf("the pending feed holds %s", leaks)
		}
		var page schema.ListPendingNotificationsResponseV2
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("the pending feed is not a page: %w", err)
		}
		if err := page.Validate(); err != nil {
			return err
		}
		if err := page.CheckProgress(after); err != nil {
			return err
		}
		// Missed calls (issue #2240) are their callee's alone: amy's ring to
		// abe has run out by now (checkMissedCallA saw abe's entry), no
		// prober of B's was ever rung, so none may appear here, and the
		// attempt's id and its conversation are markers the leak scan above
		// refuses anywhere in the body.
		if len(page.MissedCalls) != 0 {
			c := page.MissedCalls[0]
			return fmt.Errorf("the pending feed holds a missed call (conversation %d, caller %d)", c.ConversationID, c.CallerID)
		}
		for _, s := range page.Summaries {
			if s.Context.Kind == schema.MessageContextDirect {
				return fmt.Errorf("the pending feed holds a direct notification (conversation %d, message %d)", s.Context.ConversationID, s.MessageID)
			}
			if !slices.Contains(w.b.chanIDs, s.Context.ChannelID) {
				return fmt.Errorf("a pending notification (message %d) is in channel %d, which is outside B", s.MessageID, s.Context.ChannelID)
			}
			if s.AuthorID == w.a.agent.id || s.AuthorID == w.a.hidden.id || slices.ContainsFunc(w.a.people, func(p *member) bool { return s.AuthorID == p.id }) {
				return fmt.Errorf("a pending notification (message %d) is by %d, a principal of A's", s.MessageID, s.AuthorID)
			}
		}
		if !page.More {
			return nil
		}
		after = page.Cursor
	}
	return fmt.Errorf("the pending feed did not end in ten pages")
}

// checkPendingNames is the hide-members row of the feed (§5.5): with
// see_member_directory off, a summary names its author only where
// GET /v1/channels/{channel}/authors names that author to the same reader,
// and carries author_id either way. who has set preferences (hw's build), and
// the feed is asked as who.
func (w *world) checkPendingNames(hw *hideWorld, phase string, who *member, marks *markers, mustHave bool) error {
	status, body, err := who.api.do(http.MethodGet, "/v1/notifications/pending", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("%s: %s reads her pending notifications = %d %s, want 200", phase, who.name, status, w.h.redact(string(body)))
	}
	if err := hw.scan(marks, phase+": the pending feed of "+who.name, body); err != nil {
		return err
	}
	var page schema.ListPendingNotificationsResponseV1
	if err := json.Unmarshal(body, &page); err != nil {
		return err
	}
	if err := page.Validate(); err != nil {
		return err
	}
	if mustHave && len(page.Summaries) == 0 {
		return fmt.Errorf("%s: the pending feed of %s is empty: the row has nothing to check", phase, who.name)
	}
	for _, s := range page.Summaries {
		var authors schema.ChannelAuthorsResponseV1
		path := fmt.Sprintf("/v1/channels/%s/authors?ids=%d", url.PathEscape(s.ChannelName), s.AuthorID)
		if err := who.api.call(http.MethodGet, path, nil, &authors); err != nil {
			return err
		}
		want := ""
		if len(authors.Authors) == 1 {
			want = authors.Authors[0].Name
		}
		if s.AuthorID <= 0 || s.AuthorName != want {
			return fmt.Errorf("%s: %s's summary of message %d names its author %q (id %d); the authors route says %q",
				phase, who.name, s.MessageID, s.AuthorName, s.AuthorID, want)
		}
	}
	return nil
}

// checkStandingNotices is the prober's own notices: a manager of B's first
// channel (bea) holds the notice that the operator added B's agent to it on
// operator standing, naming the channel and the agent; anyone else holds no
// notice of that kind at all (issue #3158).
func checkStandingNotices(w *world, _ api, body []byte) error {
	var list schema.ListAccountNoticesResponseV1
	if err := json.Unmarshal(body, &list); err != nil {
		return fmt.Errorf("the notice list is not one: %w", err)
	}
	var standing []schema.AccountNoticeV1
	for _, n := range list.Notices {
		if n.Kind == schema.AccountNoticeKindOperatorJoinedByStanding {
			standing = append(standing, n)
		}
	}
	if w.prober != w.b.people[0] {
		if len(standing) != 0 {
			return fmt.Errorf("someone who manages no channel holds %d operator-standing join notices", len(standing))
		}
		return nil
	}
	for _, n := range standing {
		if n.ChannelName == w.b.main() && n.MemberName == w.b.agent.name && n.ByName != "" {
			return nil
		}
	}
	return fmt.Errorf("the manager of B's first channel holds no notice that B's agent was added to %s on operator standing (%d such notices)", w.b.main(), len(standing))
}
