package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/pkg/schema"
)

// The matrix: for every route of the table, what a member of group B tries
// against what group A made, and what the answer must be.
//
// The matrix runs twice, as two members of B (w.prober): bea, who joined
// through the operator's invite, may invite, holds voice, manages B's first
// channel and is in both of B's channels, so she holds every right a tester
// can; and ola, whom the operator made by hand, in B's first channel only.
// The rows an agent's credential reaches differently run a third time as B's
// agent (agentRows). Each row names one of A's objects (by name or id) or, for
// a route that only ever answers about the caller, nothing of A at all.
//
// Every answer is checked three ways:
//
//   - A refusal has the status and code the row states, and its body is
//     exactly an error document (code and message, nothing else).
//   - No body or response header, refusal or not, holds a marker of A
//     (markers.go) beyond the name or object the request itself named, and
//     an error message holds no number but that id.
//   - The same request naming something that never existed (a channel nobody
//     made, an id far past any in use) gets the same answer, byte for byte
//     once the name or id is set aside. So a refusal cannot tell B that A's
//     object exists: B learns nothing it could not learn by guessing.
//
// A row is data: adding a route to routes.go means adding a line here, and
// the coverage check (routes.go in this directory) fails the run until
// someone does.

// answer is a refusal: a status and an error code.
type answer struct {
	status int
	code   string
}

var (
	channelNotFound = answer{http.StatusNotFound, "channel_not_found"}
	operatorOnly    = answer{http.StatusForbidden, "forbidden"}
)

// subject is the thing of A's a request names (or, for the ghost request,
// something that never existed).
type subject struct {
	kind string // the kind of id (markers.go): "channel", "run", ...
	name string
	id   int64
}

// probe is one request.
type probe struct {
	method, path string
	body         any    // a JSON body, or nil
	raw          []byte // a raw body, sent with contentType, instead of body
	contentType  string
	socket       bool // a WebSocket upgrade (method GET)
	ticket       bool // with a ticket rather than the bearer
	// frame is the one-based index of the socket frame to read as the body.
	// Zero checks the handshake alone.
	frame int
	// headers replace the client's own (requestWith); "" removes one.
	headers map[string]string
}

// row is one line of the matrix.
type row struct {
	route string // the routes.go pattern this request reaches
	what  string // what B tries, for messages
	// pick is the A object the request names; nil when it names none.
	pick  func(w *world) subject
	probe func(w *world, s subject) probe
	// want is the refusal; own rows have none.
	want answer
	// own is true for a route that answers only about the caller: it must
	// succeed, and hold nothing of A.
	own bool
	// spare sends the request with B's spare credential (it signs out).
	spare bool
	// manager sends the request as B's manager rather than the current prober.
	manager bool
	// noGhost says why a row that names A's object has no ghost
	// comparison: the route never looks the thing up.
	noGhost string
	// onBehalf rows name an A member as the one acting (author_id,
	// requester_id, principal_id) on B's own channel or approval: the answer
	// is a refusal, or a success bound to the caller, never one as A.
	onBehalf bool
	// after runs once the row has passed, as the prober, for a check of its
	// own.
	after func(w *world, a api) error
	// inspect checks the body of an own row's success, as the prober.
	inspect func(w *world, a api, body []byte) error
	// mayNot is the refusal for a prober an operator did not let invite,
	// when it differs from want.
	mayNot answer
	// withPassword is the refusal for a prober who has a password (one who
	// joined through an invite), when it differs from want, which is then
	// the refusal for one who has none (ola, made by hand).
	withPassword answer
	// withoutPassword turns an own row into a refusal for a prober who has no
	// password (ola, made by hand: her credential came through
	// POST /v1/principals/{id}/credentials, which the store records as made
	// by another). The row succeeds for one who has (bea, who joined through
	// an invite and made her own credential) and states this refusal for the
	// rest. It is for a route that asks for a self-made credential: the row
	// is then the end-to-end proof that a credential made on someone's behalf
	// does not open it.
	withoutPassword answer
}

// succeedsFor is true when the row, as an own row, must succeed for prober.
func (r row) succeedsFor(prober *member) bool {
	return r.own && (r.withoutPassword == (answer{}) || prober.password)
}

// wantFor is the refusal the row states for prober.
func (r row) wantFor(prober *member) answer {
	if !prober.password && r.withoutPassword != (answer{}) {
		return r.withoutPassword
	}
	if !prober.mayInvite && r.mayNot != (answer{}) {
		return r.mayNot
	}
	if prober.password && r.withPassword != (answer{}) {
		return r.withPassword
	}
	return r.want
}

// A's objects, for pick.
func aChannel(w *world) subject {
	return subject{kind: "channel", name: w.a.channels[0], id: w.a.chanIDs[0]}
}
func aMember(w *world) subject     { return subject{kind: "principal", id: w.a.people[0].id} }
func aAgent(w *world) subject      { return subject{kind: "principal", id: w.a.agent.id} }
func aCredential(w *world) subject { return subject{kind: "credential", id: w.a.people[0].credID} }
func aFixedCredential(w *world) subject {
	return subject{kind: "credential", id: w.a.fixedCredential.credID}
}
func aMessage(w *world) subject      { return subject{kind: "message", id: w.a.root} }
func aFile(w *world) subject         { return subject{kind: "file", id: w.a.fileID} }
func aNet(w *world) subject          { return subject{kind: "net", name: w.a.netName, id: w.a.netID} }
func aConversation(w *world) subject { return subject{kind: "conversation", id: w.a.dmID} }
func aSession(w *world) subject      { return subject{kind: "session", id: w.a.sessionID} }
func aRun(w *world) subject          { return subject{kind: "run", id: w.a.runID} }
func aIntervention(w *world) subject { return subject{kind: "intervention", id: w.a.interID} }
func aApproval(w *world) subject     { return subject{kind: "approval", id: w.a.approval} }
func aOpenLink(w *world) subject     { return subject{kind: "invite", id: w.a.openInviteID} }
func aPersonal(w *world) subject     { return subject{kind: "invite", id: w.a.invites[1]} }
func aMemberLink(w *world) subject   { return subject{kind: "invite", id: w.a.memberLinkID} }
func aSignInLink(w *world) subject   { return subject{kind: "sign_in_link", id: w.a.signInLink} }

// aSignInCode is the code of A's sign-in link, by name: the password rows
// present it, and the ghost's name is a code nobody was given.
func aSignInCode(w *world) subject { return subject{kind: "sign_in_link", name: w.a.signInCode} }
func aReport(w *world) subject     { return subject{kind: "report", id: w.a.reportID} }
func aMemberName(w *world) subject { return subject{kind: "principal", name: w.a.people[0].name} }

// aHidden is the principal of A's that the operator hid, by id; aHiddenName
// by the name hiding gave it.
func aHidden(w *world) subject     { return subject{kind: "principal", id: w.a.hidden.id} }
func aHiddenName(w *world) subject { return subject{kind: "principal", name: w.a.hidden.name} }
func aWord(w *world) subject       { return subject{name: w.aName("word-root")} }

// checkWhyNotMember is the answer of who-can-and-why about the prober in a
// channel she is not in: refused, by one membership link, and nothing more.
func checkWhyNotMember(_ *world, _ api, body []byte) error {
	var r schema.PermissionWhyResponseV1
	if err := json.Unmarshal(body, &r); err != nil {
		return err
	}
	if err := r.Validate(); err != nil {
		return err
	}
	if r.Allowed || len(r.Chain) != 1 || r.Chain[0].Kind != schema.PermissionWhyLinkChannelMembership || r.Chain[0].Holds {
		return fmt.Errorf("who can and why in a channel she is not in = %s, want one failing membership link", body)
	}
	return nil
}

// checkMembersVia is the member list of B's first channel as the prober
// reads it: how each membership was made (via, issue #3147) is shown to a
// manager of the channel, bea, on every row, and to a plain member, ola, on
// none, not even her own.
func checkMembersVia(w *world, _ api, body []byte) error {
	var list schema.ListChannelMembersResponseV1
	if err := json.Unmarshal(body, &list); err != nil {
		return fmt.Errorf("the member list is not one: %w", err)
	}
	manages := false
	for _, m := range list.Members {
		if m.PrincipalID == w.prober.id {
			manages = m.Manages != nil && *m.Manages
		}
	}
	for _, m := range list.Members {
		if manages && m.Via == "" {
			return fmt.Errorf("a manager of the channel is not shown how %d's membership was made", m.PrincipalID)
		}
		if !manages && m.Via != "" {
			return fmt.Errorf("a plain member is shown how %d's membership was made (%s)", m.PrincipalID, m.Via)
		}
	}
	return nil
}

// checkDirectoryOfB checks a member of B's list of the community: every one of
// A's people is in it, A's hidden principal is not, the scope is everyone, and
// a member sees none of the operator fields.
func checkDirectoryOfB(w *world, _ api, body []byte) error {
	if bytes.Contains(body, []byte(`"upload_storage"`)) {
		return fmt.Errorf("a member sees upload storage in the public directory")
	}
	var page schema.ServerMembersResponseV1
	if err := json.Unmarshal(body, &page); err != nil {
		return fmt.Errorf("the directory is not a member list: %w", err)
	}
	if err := page.Validate(); err != nil {
		return err
	}
	if page.Scope != schema.DirectoryScopeEveryone {
		return fmt.Errorf("the directory's scope is %q, want everyone", page.Scope)
	}
	listed := map[int64]bool{}
	for _, m := range page.Members {
		listed[m.ID] = true
		if m.VoiceAllowed != nil || m.MayInvite != nil || m.InvitedBy != nil || m.Owner {
			return fmt.Errorf("a member sees the operator fields of %s", m.Name)
		}
	}
	for _, m := range append(slices.Clone(w.a.people), w.a.agent, w.b.agent) {
		if !listed[m.id] {
			return fmt.Errorf("%s (%d) is not in the directory", m.name, m.id)
		}
	}
	if listed[w.a.hidden.id] {
		return fmt.Errorf("the hidden principal %d of A's is in the directory", w.a.hidden.id)
	}
	return nil
}

// ghost is the subject of the comparison request: nothing by that name or id
// was ever made.
func (w *world) ghost() subject { return subject{name: "ghost-" + w.btag, id: 987654321} }

// request builders.
func get(path string) probe            { return probe{method: http.MethodGet, path: path} }
func del(path string) probe            { return probe{method: http.MethodDelete, path: path} }
func post(path string, body any) probe { return probe{method: http.MethodPost, path: path, body: body} }
func put(path string, body any) probe  { return probe{method: http.MethodPut, path: path, body: body} }
func sock(path, channel string, q url.Values, ticket bool) probe {
	if q == nil {
		q = url.Values{}
	}
	q.Set("channel", channel)
	return probe{method: http.MethodGet, path: path + "?" + q.Encode(), socket: true, ticket: ticket}
}

func ch(s subject) string { return "/v1/channels/" + url.PathEscape(s.name) }
func id(n int64) string   { return itoa(n) }

// matrixRows is the matrix.
func matrixRows() []row {
	return slices.Concat(coreMatrixRows(), reactionMatrixRows(), editMatrixRows(), botMatrixRows(), notificationMatrixRows(), personMatrixRows(), avatarMatrixRows(), dmMatrixRows(), callMatrixRows(), translationMatrixRows(),
		recoveryPublicRows(aMemberName), recoveryQueueRows(operatorOnly))
}

func coreMatrixRows() []row {
	byChannel := func(route, what string, p func(w *world, s subject) probe) row {
		return row{route: route, what: what, pick: aChannel, probe: p, want: channelNotFound}
	}
	operator := func(route, what string, pick func(*world) subject, p func(w *world, s subject) probe) row {
		return row{route: route, what: what, pick: pick, probe: p, want: operatorOnly}
	}
	own := func(route, what string, p func(w *world, s subject) probe) row {
		return row{route: route, what: what, probe: p, own: true}
	}
	bChannel := func(w *world) string { return w.b.main() }
	transmit := schema.VoiceTransmitReportV1{State: schema.VoiceTransmitStateStarted}
	presenceState := schema.VoicePresenceStateV1{ParticipantSID: "PA_mic", Revision: 1, Muted: true}
	companion := schema.VoiceCompanionRequestV1{Publish: schema.VoiceCompanionPublishScreen, Subscribe: true}
	companionAudio := schema.VoiceCompanionAudioRequestV1{Scope: schema.VoiceShareAudioScopeApplication}
	companionAudioPerson := schema.VoiceCompanionAudioRequestV1{Scope: schema.VoiceShareAudioScopeApplication, Publisher: schema.VoiceShareAudioPublisherPerson}
	return []row{
		// Sockets: refused before the upgrade.
		byChannel("GET /v0/ws", "opens the v0 message socket of A's channel", func(_ *world, s subject) probe { return sock("/v0/ws", s.name, nil, false) }),
		byChannel("GET /v1/ws", "opens the v1 message socket of A's channel", func(_ *world, s subject) probe { return sock("/v1/ws", s.name, nil, false) }),
		byChannel("GET /v2/ws", "opens the v2 message socket of A's channel", func(_ *world, s subject) probe { return sock("/v2/ws", s.name, nil, false) }),
		byChannel("GET /v2/ws", "opens the v2 message socket of A's channel with a ticket", func(_ *world, s subject) probe { return sock("/v2/ws", s.name, nil, true) }),
		byChannel("GET /v1/events/ws", "opens the events socket of A's channel", func(_ *world, s subject) probe { return sock("/v1/events/ws", s.name, nil, false) }),
		byChannel("GET /v1/events/ws", "opens the events socket of A's channel with a ticket", func(_ *world, s subject) probe { return sock("/v1/events/ws", s.name, nil, true) }),
		{route: "GET /v1/events/ws", what: "opens the events socket of B's channel keeping A's session alive", pick: aSession,
			want: answer{http.StatusNotFound, "session_not_found"},
			probe: func(w *world, s subject) probe {
				return sock("/v1/events/ws", bChannel(w), url.Values{"session": {id(s.id)}}, true)
			}},
		byChannel("GET /v1/voice/ws", "opens the voice presence socket of A's channel", func(_ *world, s subject) probe { return sock("/v1/voice/ws", s.name, nil, false) }),
		byChannel("GET /v1/voice/ws", "opens the voice presence socket of A's channel with a ticket", func(_ *world, s subject) probe { return sock("/v1/voice/ws", s.name, nil, true) }),
		own("POST /v1/ws-tickets", "asks for a socket ticket", func(*world, subject) probe { return post("/v1/ws-tickets", nil) }),

		// Who B is, and B's channels.
		own("GET /v1/whoami", "asks who she is", func(*world, subject) probe { return get("/v1/whoami") }),
		// Preview as member (issue #1516; the preview phase, preview.go, has the
		// administrator's side). Without the header the entry read is the same
		// 400 for everyone; with it, a member who holds neither permission is
		// refused before the target is looked up, the same for A's member as
		// for an id nobody has.
		{route: "GET /v1/preview", what: "asks for a preview with no target", want: answer{http.StatusBadRequest, "invalid_request"},
			probe: func(*world, subject) probe { return get("/v1/preview") }},
		{route: "GET /v1/preview", what: "previews an A member", pick: aMember, want: operatorOnly,
			probe: func(_ *world, s subject) probe {
				return probe{method: http.MethodGet, path: "/v1/preview", headers: map[string]string{previewHeader: id(s.id)}}
			}},
		// Who can, and why (issue #3251): about someone else it is the
		// preview's rule, refused before the target is looked up; about
		// herself it needs nothing, and A's private channel answers exactly
		// as a channel that never existed (one failing membership link, and
		// no name).
		{route: "GET /v1/permissions/why", what: "asks who can and why about an A member", pick: aMember, want: operatorOnly,
			probe: func(_ *world, s subject) probe {
				return get("/v1/permissions/why?action=use_voice&principal=" + id(s.id))
			}},
		{route: "GET /v1/permissions/why", what: "asks who can and why about herself in A's channel", pick: aChannel, own: true,
			inspect: checkWhyNotMember,
			probe:   func(_ *world, s subject) probe { return get("/v1/permissions/why?action=read&channel=" + id(s.id)) }},
		own("GET /v1/channels", "lists her channels", func(*world, subject) probe { return get("/v1/channels") }),
		operator("POST /v0/channels", "makes a channel with A's channel's name", aChannel, func(_ *world, s subject) probe {
			return post("/v0/channels", schema.CreateChannelRequest{Name: s.name})
		}),
		// Member channel creation (issue #981) is the documented existence
		// oracle on private names (community model §5, R2): A's private
		// channel's name collides, and the answer is the one 409 every
		// collision gets, counted against B's daily attempts and audited
		// without the name.
		{route: "POST /v1/channels", what: "makes a channel with A's private channel's name", pick: aChannel,
			want:    answer{http.StatusConflict, "channel_exists"},
			noGhost: "the documented oracle: a name nobody holds is created, not refused; the 409 is bounded and audited instead",
			after:   checkCreateRefusedAudited,
			probe: func(_ *world, s subject) probe {
				return post("/v1/channels", schema.CreateChannelRequestV1{Name: s.name, Visibility: schema.ChannelPrivate})
			}},
		// Channel settings (issue #981) are an operator's: refused before
		// the id is looked up, the same for A's private channel as for one
		// that never existed.
		operator("PUT /v1/channels/{id}/settings", "changes A's private channel's settings", aChannel, func(_ *world, s subject) probe {
			public := schema.ChannelPublic
			return put("/v1/channels/"+id(s.id)+"/settings", schema.ChannelSettingsRequestV1{Visibility: &public})
		}),
		// Archiving is the same route and the same gate (issue #844): refused
		// before the id is looked up, so the archived field tells B nothing
		// of A's channel, and A's channel is not archived by the attempt.
		operator("PUT /v1/channels/{id}/settings", "archives A's private channel", aChannel, func(_ *world, s subject) probe {
			archived := true
			return put("/v1/channels/"+id(s.id)+"/settings", schema.ChannelSettingsRequestV1{Archived: &archived})
		}),
		// The channel directory (issue #982): B's member finds A's public
		// channel and none of A's private ones, with no counts; the
		// listing of every channel is manage_channels', refused to her.
		{route: "GET /v1/directory/channels", what: "lists the channel directory", own: true, inspect: checkDirectory,
			probe: func(*world, subject) probe { return get("/v1/directory/channels") }},
		{route: "GET /v1/directory/channels", what: "lists every channel with ?scope=all", want: operatorOnly,
			probe: func(*world, subject) probe { return get("/v1/directory/channels?scope=all") }},
		// Self-join and leave (issue #982): A's private channel is the
		// ghost's 404, whichever she asks.
		byChannel("POST /v1/channels/{channel}/join", "joins A's private channel", func(_ *world, s subject) probe { return post(ch(s)+"/join", nil) }),
		byChannel("POST /v1/channels/{channel}/leave", "leaves A's private channel", func(_ *world, s subject) probe { return post(ch(s)+"/leave", nil) }),
		// Renaming a channel (issue #791) hides A's channel from B's members,
		// including a manager of a different channel.
		byChannel("PUT /v1/channels/{id}/name", "renames A's channel", func(_ *world, s subject) probe {
			return put("/v1/channels/"+id(s.id)+"/name", schema.RenameChannelRequestV1{Name: "renamed", From: s.name})
		}),
		// Temporary rooms (issue #3234). The server makes none yet, whatever
		// the channel; a room is changed by its id, and A's channel is none
		// B's member can see (temporaryrooms.go has the rooms' own rows).
		{route: "POST /v1/channels/{lobby}/temporary-rooms", what: "starts a temporary room from A's channel", pick: aChannel,
			want: answer{http.StatusConflict, schema.ErrorCodeTemporaryRoomsOff},
			probe: func(_ *world, s subject) probe {
				return post(ch(s)+"/temporary-rooms", schema.CreateTemporaryRoomRequestV1{})
			}},
		byChannel("PUT /v1/temporary-rooms/{id}", "changes A's channel as if it were a room", func(_ *world, s subject) probe {
			return put("/v1/temporary-rooms/"+id(s.id), schema.PutTemporaryRoomRequestV1{Capacity: ptr(int64(2))})
		}),
		byChannel("POST /v1/temporary-rooms/{id}/join", "joins A's channel as if it were a room", func(_ *world, s subject) probe {
			return post("/v1/temporary-rooms/"+id(s.id)+"/join", nil)
		}),
		// Ending a room (issue #3236) is by its id too, and A's channel is none.
		byChannel("DELETE /v1/temporary-rooms/{id}", "ends A's channel as if it were a room", func(_ *world, s subject) probe {
			return del("/v1/temporary-rooms/" + id(s.id))
		}),
		// Setting a channel's topic (issue #1503) hides A's channel from B's
		// members, a manager of a different channel included: the class
		// answers channel_not_found before the body is read.
		byChannel("PUT /v1/channels/{id}/topic", "sets the topic of A's channel", func(_ *world, s subject) probe {
			return put("/v1/channels/"+id(s.id)+"/topic", schema.SetChannelTopicRequestV1{Topic: "hijacked"})
		}),
		operator("POST /v0/principals", "makes a principal with an A member's name", aMemberName, func(_ *world, s subject) probe {
			return post("/v0/principals", schema.CreatePrincipalRequest{Kind: schema.PrincipalHuman, Name: s.name})
		}),
		operator("POST /v0/principals", "makes a principal with an external ref and an A member's name", aMemberName, func(_ *world, s subject) probe {
			ref := "isolation-provisioner-ref"
			return post("/v0/principals", schema.CreatePrincipalRequest{Kind: schema.PrincipalHuman, Name: s.name, ExternalRef: &ref})
		}),
		operator("PUT /v1/principals/{id}/name", "renames an A member", aMember, func(_ *world, s subject) probe {
			return put("/v1/principals/"+id(s.id)+"/name", schema.RenamePrincipalRequestV1{Name: "renamed"})
		}),
		operator("PUT /v1/principals/{id}/role", "changes an A member's role", aMember, func(_ *world, s subject) probe {
			return put("/v1/principals/"+id(s.id)+"/role", schema.RoleChangeRequestV1{Role: schema.RoleOperator})
		}),
		// Password sign-in (issue #707): B tries an A member's name with a
		// password of her own. The answer is the one auth_failed, and the
		// ghost comparison shows it is the same bytes for a name nobody has,
		// so it does not even say that A's member exists.
		{route: "POST /v1/login", what: "signs in as an A member with a password of her own", pick: aMemberName,
			want: answer{http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
			probe: func(_ *world, s subject) probe {
				return post("/v1/login", schema.LoginRequestV1{Name: s.name, Password: proberLoginPassword})
			}},
		// Passwords (issue #708). B presents the operator's sign-in link for
		// an A member as her own enrollment proof, and as a reset: a link is
		// for one person and one purpose, and either way the answer is the one
		// sign_in_link_invalid, the same bytes as for a code nobody was given.
		// A B member who chose a password when she joined (bea, #713) is
		// refused as already set before the proof is read: A's link does
		// nothing for her either, and the ghost shows the same bytes.
		// The change and the re-authentication name nothing of A's: a B
		// member with no password (ola) is told so, and bea is told the
		// guess is wrong.
		{route: "POST /v1/password/mine", what: "sets her first password with an A member's sign-in link as the proof", pick: aSignInCode,
			want:         answer{http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid},
			withPassword: answer{http.StatusConflict, schema.ErrorCodePasswordAlreadySet},
			probe: func(_ *world, s subject) probe {
				// The ghost is a well-formed code nobody was given, so the
				// comparison is between A's link and an unknown one, not a
				// malformed one, which the route refuses before it looks at
				// the caller's password.
				proof := s.name
				if !strings.HasPrefix(proof, schema.SignInLinkCodePrefix) {
					proof = schema.SignInLinkCodePrefix + strings.Repeat("Q", schema.SignInLinkCodeLength-len(schema.SignInLinkCodePrefix))
				}
				return post("/v1/password/mine", schema.SetPasswordRequestV1{Password: proberPassword, Proof: proof})
			}},
		invalidResetLinkRow(),
		{route: "GET /v1/password/recovery/codes", what: "reads only the count for her own recovery code set",
			own: true, withoutPassword: answer{http.StatusForbidden, schema.ErrorCodeOwnSignInRequired},
			probe: func(*world, subject) probe { return get(recoveryCodesPath) }},
		{route: "POST /v1/password/recovery/codes", what: "tries to replace her recovery code set without a fresh proof",
			want:         answer{http.StatusForbidden, schema.ErrorCodeOwnSignInRequired},
			withPassword: answer{http.StatusForbidden, schema.ErrorCodeReauthRequired},
			probe:        func(*world, subject) probe { return post(recoveryCodesPath, nil) }},
		recoveryCodeRefusalRow(),
		{route: "PUT /v1/password/mine", what: "changes her password with a wrong guess at the current one",
			want:         answer{http.StatusConflict, schema.ErrorCodePasswordNotSet},
			withPassword: answer{http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
			probe: func(*world, subject) probe {
				return put("/v1/password/mine", schema.ChangePasswordRequestV1{Current: guessedPassword, Password: proberPassword})
			}},
		{route: "POST /v1/reauth", what: "proves her password with a wrong guess",
			want:         answer{http.StatusConflict, schema.ErrorCodePasswordNotSet},
			withPassword: answer{http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
			probe: func(*world, subject) probe {
				return post("/v1/reauth", schema.ReauthRequestV1{Password: guessedPassword})
			}},

		// Messages, every version, search and threads.
		byChannel("POST /v0/channels/{channel}/messages", "posts to A's channel (v0)", func(w *world, s subject) probe {
			return post("/v0/channels/"+s.name+"/messages", schema.PostMessageRequest{AuthorID: w.prober.id, Body: "hello"})
		}),
		byChannel("GET /v0/channels/{channel}/messages", "reads A's channel (v0)", func(_ *world, s subject) probe { return get("/v0/channels/" + s.name + "/messages") }),
		byChannel("POST /v1/channels/{channel}/messages", "posts to A's channel (v1)", func(w *world, s subject) probe {
			return post(ch(s)+"/messages", schema.PostMessageRequestV1{AuthorID: w.prober.id, Body: "hello"})
		}),
		byChannel("GET /v1/channels/{channel}/messages", "reads A's channel (v1)", func(_ *world, s subject) probe { return get(ch(s) + "/messages") }),
		byChannel("POST /v2/channels/{channel}/messages", "posts to A's channel (v2)", func(_ *world, s subject) probe {
			return post("/v2/channels/"+s.name+"/messages", schema.PostMessageRequestV2{Body: "hello"})
		}),
		{route: "POST /v2/channels/{channel}/messages", what: "posts to A's private announcement channel",
			pick: func(w *world) subject {
				return subject{kind: "channel", id: w.a.announcement.ID, name: w.a.announcement.Name}
			},
			probe: func(_ *world, s subject) probe {
				return post("/v2/channels/"+s.name+"/messages", schema.PostMessageRequestV2{Body: "announcement probe"})
			},
			want:  channelNotFound,
			after: func(w *world, _ api) error { return w.checkAnnouncementUnwritten() },
		},
		byChannel("GET /v2/channels/{channel}/messages", "reads A's channel (v2)", func(_ *world, s subject) probe { return get("/v2/channels/" + s.name + "/messages") }),
		{route: "GET /v2/channels/{channel}/messages", what: "reads A's thread in A's channel", pick: aChannel, want: channelNotFound,
			probe: func(w *world, s subject) probe {
				return get("/v2/channels/" + s.name + "/messages?thread=" + id(w.a.root))
			}},
		byChannel("GET /v2/channels/{channel}/messages/search", "searches A's channel", func(w *world, s subject) probe {
			return get("/v2/channels/" + s.name + "/messages/search?" + url.Values{"q": {aWord(w).name}}.Encode())
		}),
		{route: "GET /v2/channels/{channel}/messages", what: "reads A's thread through her own channel", pick: aMessage,
			want: answer{http.StatusNotFound, "thread_not_found"},
			probe: func(w *world, s subject) probe {
				return get("/v2/channels/" + bChannel(w) + "/messages?thread=" + id(s.id))
			}},
		{route: "POST /v2/channels/{channel}/messages", what: "replies in her own channel to A's message", pick: aMessage,
			want: answer{http.StatusNotFound, "thread_not_found"},
			probe: func(w *world, s subject) probe {
				return post("/v2/channels/"+bChannel(w)+"/messages", schema.PostMessageRequestV2{Body: "a reply", ThreadRootID: s.id})
			}},
		{route: "POST /v2/channels/{channel}/messages", what: "whispers in her own channel to an A member", pick: aMember,
			want: answer{http.StatusBadRequest, "invalid_audience"},
			probe: func(w *world, s subject) probe {
				return post("/v2/channels/"+bChannel(w)+"/messages", schema.PostMessageRequestV2{Body: "psst",
					Audience: &schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{s.id}}})
			}},
		{route: "POST /v2/channels/{channel}/messages", what: "posts in her own channel to A's net", pick: aNet,
			want: answer{http.StatusNotFound, "net_not_found"},
			probe: func(w *world, s subject) probe {
				return post("/v2/channels/"+bChannel(w)+"/messages", schema.PostMessageRequestV2{Body: "to the net",
					Audience: &schema.Audience{Kind: schema.AudienceKindNet, NetID: s.id}})
			}},
		{route: "POST /v2/channels/{channel}/messages", what: "attaches A's file to a message in her own channel", pick: aFile,
			want: answer{http.StatusBadRequest, "invalid_file_attachment"},
			probe: func(w *world, s subject) probe {
				data, _ := json.Marshal(schema.FileAttachmentV1{FileIDs: []int64{s.id}})
				return post("/v2/channels/"+bChannel(w)+"/messages", schema.PostMessageRequestV2{Body: "see attached",
					Payload: &schema.Payload{Schema: schema.FileAttachmentV1Name, Data: data}})
			}},

		// Typing (issue #1829) is refused as the same post is.
		byChannel("POST /v2/channels/{channel}/typing", "types in A's channel", func(_ *world, s subject) probe {
			return post("/v2/channels/"+s.name+"/typing", schema.TypingRequestV1{})
		}),
		{route: "POST /v2/channels/{channel}/typing", what: "types a reply in her own channel to A's message", pick: aMessage,
			want: answer{http.StatusNotFound, "thread_not_found"},
			probe: func(w *world, s subject) probe {
				return post("/v2/channels/"+bChannel(w)+"/typing", schema.TypingRequestV1{ThreadRootID: s.id})
			}},
		{route: "POST /v2/channels/{channel}/typing", what: "types a whisper in her own channel to an A member", pick: aMember,
			want: answer{http.StatusBadRequest, "invalid_audience"},
			probe: func(w *world, s subject) probe {
				return post("/v2/channels/"+bChannel(w)+"/typing", schema.TypingRequestV1{
					Audience: &schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{s.id}}})
			}},
		{route: "POST /v2/channels/{channel}/typing", what: "types in her own channel to A's net", pick: aNet,
			want: answer{http.StatusNotFound, "net_not_found"},
			probe: func(w *world, s subject) probe {
				return post("/v2/channels/"+bChannel(w)+"/typing", schema.TypingRequestV1{
					Audience: &schema.Audience{Kind: schema.AudienceKindNet, NetID: s.id}})
			}},

		// B's own views hold nothing of A either.
		own("GET /v0/channels/{channel}/messages", "reads her own channel (v0)", func(w *world, _ subject) probe { return get("/v0/channels/" + bChannel(w) + "/messages") }),
		own("GET /v1/channels/{channel}/messages", "reads her own channel (v1)", func(w *world, _ subject) probe { return get("/v1/channels/" + bChannel(w) + "/messages") }),
		own("GET /v2/channels/{channel}/messages", "reads her own channel (v2)", func(w *world, _ subject) probe { return get("/v2/channels/" + bChannel(w) + "/messages") }),
		{route: "GET /v2/channels/{channel}/messages/search", what: "searches her own channel for A's words", pick: aWord, own: true,
			probe: func(w *world, s subject) probe {
				return get("/v2/channels/" + bChannel(w) + "/messages/search?" + url.Values{"q": {s.name}}.Encode())
			}},
		{route: "GET /v1/channels/{channel}/members", what: "lists her own channel's members", own: true, inspect: checkMembersVia,
			probe: func(w *world, _ subject) probe { return get("/v1/channels/" + bChannel(w) + "/members") }},
		own("GET /v1/channels/{channel}/nets", "lists her own channel's nets", func(w *world, _ subject) probe { return get("/v1/channels/" + bChannel(w) + "/nets") }),
		own("GET /v1/sessions", "reads her own channel's roster", func(w *world, _ subject) probe { return get("/v1/sessions?channel=" + bChannel(w)) }),
		own("GET /v1/runs", "lists her own channel's runs", func(w *world, _ subject) probe { return get("/v1/runs?channel=" + bChannel(w)) }),
		own("GET /v1/channels/{channel}/voice", "reads her own channel's voice presence", func(w *world, _ subject) probe { return get("/v1/channels/" + bChannel(w) + "/voice") }),
		// Voice occupancy (issue #596): a row for each of her channels and
		// none for A's, not even a zero; the socket's first frame is the same.
		{route: "GET /v1/voice/occupancy", what: "reads her voice occupancy", own: true, inspect: checkOwnOccupancy,
			probe: func(*world, subject) probe { return get("/v1/voice/occupancy") }},
		{route: "GET /v1/voice/occupancy/ws", what: "opens her voice occupancy socket", own: true, inspect: checkOwnOccupancy,
			probe: func(*world, subject) probe { return occupancySock(false) }},
		{route: "GET /v1/voice/occupancy/ws", what: "opens her voice occupancy socket with a ticket", own: true, inspect: checkOwnOccupancy,
			probe: func(*world, subject) probe { return occupancySock(true) }},

		// Files.
		{route: "POST /v2/channels/{channel}/files", what: "uploads a file to A's channel", pick: aChannel, want: channelNotFound,
			probe: func(_ *world, s subject) probe {
				return probe{method: http.MethodPost, path: "/v2/channels/" + s.name + "/files?filename=x.txt", raw: []byte("x"), contentType: "text/plain"}
			}},
		{route: "GET /v2/files/{id}/meta", what: "reads the metadata of A's file", pick: aFile, want: answer{http.StatusNotFound, "file_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v2/files/" + id(s.id) + "/meta") }},
		{route: "GET /v2/files/{id}", what: "downloads A's file", pick: aFile, want: answer{http.StatusNotFound, "file_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v2/files/" + id(s.id)) }},

		// Members and nets.
		byChannel("GET /v1/channels/{channel}/members", "lists A's channel's members", func(_ *world, s subject) probe { return get(ch(s) + "/members") }),
		// Naming authors (issue #988) sits behind the member list's gate: A's
		// channel is the one channel-not-found to B, whoever it asks about.
		byChannel("GET /v1/channels/{channel}/authors", "asks who wrote in A's channel", func(w *world, s subject) probe {
			return get(ch(s) + "/authors?ids=" + id(w.a.people[0].id))
		}),
		// The channel's server-written notices (issue #3189) sit behind the
		// history's gate: A's channel is the one channel-not-found to B.
		byChannel("GET /v1/channels/{channel}/notices", "reads A's channel's notices", func(_ *world, s subject) probe { return get(ch(s) + "/notices") }),
		byChannel("POST /v1/channels/{channel}/members", "adds an A member by name to A's channel", func(w *world, s subject) probe {
			return post(ch(s)+"/members", schema.AddChannelMemberRequestV1{Name: w.a.people[0].name})
		}),
		byChannel("PUT /v1/channels/{channel}/members/{principal_id}", "adds herself to A's channel", func(w *world, s subject) probe {
			return put(ch(s)+"/members/"+id(w.prober.id), nil)
		}),
		byChannel("DELETE /v1/channels/{channel}/members/{principal_id}", "removes an A member from A's channel", func(w *world, s subject) probe {
			return del(ch(s) + "/members/" + id(w.a.people[0].id))
		}),
		// Channel entry bans (issue #851, moderation design §6, §9 case 1): the
		// channel-manager class, so a member of B and B's own manager (who
		// manages B's channel and is not in A's) are told A's channel does not
		// exist, whoever the target, for the list, the ban and the unban.
		byChannel("GET /v1/channels/{channel}/bans", "lists the bans of A's channel", func(_ *world, s subject) probe { return get(ch(s) + "/bans") }),
		byChannel("PUT /v1/channels/{channel}/bans/{principal_id}", "bans an A member from A's channel", func(w *world, s subject) probe {
			return put(ch(s)+"/bans/"+id(w.a.people[0].id), nil)
		}),
		byChannel("DELETE /v1/channels/{channel}/bans/{principal_id}", "lifts a ban on an A member in A's channel", func(w *world, s subject) probe {
			return del(ch(s) + "/bans/" + id(w.a.people[0].id))
		}),
		{route: "GET /v1/channels/{channel}/bans", what: "lists the bans of A's channel, as B's manager", pick: aChannel, manager: true, want: channelNotFound,
			probe: func(_ *world, s subject) probe { return get(ch(s) + "/bans") }},
		{route: "PUT /v1/channels/{channel}/bans/{principal_id}", what: "bans an A member from A's channel, as B's manager", pick: aChannel, manager: true, want: channelNotFound,
			probe: func(w *world, s subject) probe { return put(ch(s)+"/bans/"+id(w.a.people[0].id), nil) }},
		{route: "DELETE /v1/channels/{channel}/bans/{principal_id}", what: "lifts a ban on an A member in A's channel, as B's manager", pick: aChannel, manager: true, want: channelNotFound,
			probe: func(w *world, s subject) probe { return del(ch(s) + "/bans/" + id(w.a.people[0].id)) }},
		// A manager adds any member (issue #983, ADR-013 O10), so A's people are
		// no longer refused to B's manager. What stays refused, with the one
		// 404 of a principal never issued, is whoever is not a member: A's
		// hidden principal, a ghost id and a ghost name answer identical bytes.
		{route: "PUT /v1/channels/{channel}/members/{principal_id}", what: "has B's manager add A's hidden principal by id to B's channel", pick: aHidden, manager: true,
			want: answer{http.StatusNotFound, "principal_not_found"},
			probe: func(w *world, s subject) probe {
				return put("/v1/channels/"+bChannel(w)+"/members/"+id(s.id), nil)
			}},
		{route: "POST /v1/channels/{channel}/members", what: "has B's manager add A's hidden principal by name to B's channel", pick: aHiddenName, manager: true,
			want: answer{http.StatusNotFound, "principal_not_found"},
			probe: func(w *world, s subject) probe {
				return post("/v1/channels/"+bChannel(w)+"/members", schema.AddChannelMemberRequestV1{Name: s.name})
			}},
		// The add by id (issue #1206) answers A's hidden principal exactly as
		// by name and as the PUT.
		{route: "POST /v1/channels/{channel}/members", what: "has B's manager add A's hidden principal by id to B's channel", pick: aHidden, manager: true,
			want: answer{http.StatusNotFound, "principal_not_found"},
			probe: func(w *world, s subject) probe {
				return post("/v1/channels/"+bChannel(w)+"/members", schema.AddChannelMemberRequestV1{ID: s.id})
			}},
		// The community's member list: a member of B sees A's people (which
		// are not markers after the split, design section 8), and not the
		// hidden one, and none of the operator fields.
		{route: "GET /v1/directory/members", what: "lists the community's members", own: true, inspect: checkDirectoryOfB,
			probe: func(*world, subject) probe { return get("/v1/directory/members") }},
		operator("POST /v1/channels/{channel}/nets", "makes a net in A's channel", aChannel, func(_ *world, s subject) probe {
			return post(ch(s)+"/nets", schema.CreateNetRequestV1{Name: "b-net"})
		}),
		byChannel("GET /v1/channels/{channel}/nets", "lists A's channel's nets", func(_ *world, s subject) probe { return get(ch(s) + "/nets") }),
		operator("DELETE /v1/channels/{channel}/nets/{net}", "archives A's net", aNet, func(w *world, s subject) probe {
			return del("/v1/channels/" + w.a.channels[0] + "/nets/" + s.name)
		}),
		operator("PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}", "joins A's net", aNet, func(w *world, s subject) probe {
			return put("/v1/channels/"+w.a.channels[0]+"/nets/"+s.name+"/members/"+id(w.prober.id), schema.PutNetMemberRequestV1{Role: schema.NetRoleMember})
		}),
		operator("DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}", "removes an A member from A's net", aNet, func(w *world, s subject) probe {
			return del("/v1/channels/" + w.a.channels[0] + "/nets/" + s.name + "/members/" + id(w.a.people[0].id))
		}),

		// Voice and the share.
		byChannel("POST /v1/channels/{channel}/voice/session", "asks for a voice session in A's channel", func(_ *world, s subject) probe { return post(ch(s)+"/voice/session", nil) }),
		byChannel("GET /v1/channels/{channel}/voice/session", "asks about a join in A's channel", func(_ *world, s subject) probe {
			return get(ch(s) + "/voice/session?join=fixture-join-0001")
		}),
		byChannel("POST /v1/channels/{channel}/voice/transmit", "reports transmitting in A's channel", func(_ *world, s subject) probe { return post(ch(s)+"/voice/transmit", transmit) }),
		byChannel("PUT /v1/channels/{channel}/voice/presence-state", "reports mute state in A's channel", func(_ *world, s subject) probe {
			return put(ch(s)+"/voice/presence-state", presenceState)
		}),
		byChannel("POST /v1/channels/{channel}/voice/share", "claims A's room's share", func(_ *world, s subject) probe { return post(ch(s)+"/voice/share", nil) }),
		byChannel("DELETE /v1/channels/{channel}/voice/share", "stops A's room's share", func(_ *world, s subject) probe { return del(ch(s) + "/voice/share") }),
		// Several shares at once (issue #1483, design §9.4): the claim's body
		// is read after the caller is known to be a member, so B's member is
		// told A's channel does not exist whatever the body; a moderator's
		// stop names the person with ?principal=, and B's member, B's manager
		// and an operator who is not a member of A's channel are told the
		// same as for a channel that never existed, with no marker.
		byChannel("POST /v1/channels/{channel}/voice/share", "claims a share in A's room with a quality body", func(_ *world, s subject) probe {
			return post(ch(s)+"/voice/share", schema.VoiceShareRequestV1{Quality: &schema.VoiceShareQuality{Resolution: schema.VoiceShareResolution1080p, FrameRate: 60}})
		}),
		byChannel("POST /v1/channels/{channel}/voice/share", "claims a share in A's room with a malformed body", func(_ *world, s subject) probe {
			return post(ch(s)+"/voice/share", map[string]any{"quality": "best"})
		}),
		byChannel("DELETE /v1/channels/{channel}/voice/share", "stops an A member's share in A's room", func(w *world, s subject) probe {
			return del(ch(s) + "/voice/share?" + schema.VoiceSharePrincipalParam + "=" + id(w.a.people[0].id))
		}),
		{route: "DELETE /v1/channels/{channel}/voice/share", what: "stops an A member's share in A's room, as B's manager", pick: aChannel, manager: true, want: channelNotFound,
			probe: func(w *world, s subject) probe {
				return del(ch(s) + "/voice/share?" + schema.VoiceSharePrincipalParam + "=" + id(w.a.people[0].id))
			}},
		// The pair is refused 400 before the channel is looked at, so it says
		// the same for A's channel and for one that never existed.
		{route: "DELETE /v1/channels/{channel}/voice/share", what: "stops an A member's share in A's room, naming a started_at too", pick: aChannel, want: answer{http.StatusBadRequest, "invalid_request"},
			probe: func(w *world, s subject) probe {
				return del(ch(s) + "/voice/share?" + schema.VoiceSharePrincipalParam + "=" + id(w.a.people[0].id) + "&" + schema.VoiceShareClaimParam + "=2026-01-01T00:00:00.000Z")
			}},
		// The camera (issue #1241, ADR-015): a claim, a release, and the stop
		// of an A member's camera, which needs manage_channels that no member
		// of B holds, all answered as for a channel that never existed.
		byChannel("POST /v1/channels/{channel}/voice/camera", "claims a camera in A's room", func(_ *world, s subject) probe { return post(ch(s)+"/voice/camera", nil) }),
		byChannel("DELETE /v1/channels/{channel}/voice/camera", "releases a camera in A's room", func(_ *world, s subject) probe { return del(ch(s) + "/voice/camera") }),
		byChannel("DELETE /v1/channels/{channel}/voice/camera", "stops an A member's camera in A's room", func(w *world, s subject) probe {
			return del(ch(s) + "/voice/camera?" + schema.VoiceCameraPrincipalParam + "=" + id(w.a.people[0].id))
		}),
		// Voice-only removal (issue #850, moderation design §4, §9 case 1): a
		// channel-manager route, so a member of B is told A's channel does not
		// exist whoever the target is, and so is B's own manager, who manages
		// B's channel and is not in A's.
		byChannel("DELETE /v1/channels/{channel}/voice/participants/{principal_id}", "removes an A member from voice in A's channel", func(w *world, s subject) probe {
			return del(ch(s) + "/voice/participants/" + id(w.a.people[0].id))
		}),
		{route: "DELETE /v1/channels/{channel}/voice/participants/{principal_id}", what: "removes an A member from voice in A's channel, as B's manager", pick: aChannel, manager: true, want: channelNotFound,
			probe: func(w *world, s subject) probe { return del(ch(s) + "/voice/participants/" + id(w.a.people[0].id)) }},
		// The moderator's mute (issue #3607, moderation design §12): the class
		// and the answers of the removal above.
		byChannel("PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute", "mutes an A member for everyone in A's channel", func(w *world, s subject) probe {
			return put(ch(s)+"/voice/participants/"+id(w.a.people[0].id)+"/mute", nil)
		}),
		byChannel("DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute", "lifts an A member's mute in A's channel", func(w *world, s subject) probe {
			return del(ch(s) + "/voice/participants/" + id(w.a.people[0].id) + "/mute")
		}),
		byChannel("GET /v1/channels/{channel}/voice/mutes", "lists the mutes of A's channel", func(_ *world, s subject) probe { return get(ch(s) + "/voice/mutes") }),
		{route: "PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute", what: "mutes an A member for everyone in A's channel, as B's manager", pick: aChannel, manager: true, want: channelNotFound,
			probe: func(w *world, s subject) probe {
				return put(ch(s)+"/voice/participants/"+id(w.a.people[0].id)+"/mute", nil)
			}},
		byChannel("POST /v1/channels/{channel}/voice/companion", "asks for a screen companion in A's room", func(_ *world, s subject) probe { return post(ch(s)+"/voice/companion", companion) }),
		byChannel("DELETE /v1/channels/{channel}/voice/companion", "removes a companion from A's room", func(_ *world, s subject) probe { return del(ch(s) + "/voice/companion") }),
		// The companion's share audio (issue #898): the consent and its withdrawal.
		byChannel("PUT /v1/channels/{channel}/voice/companion/audio", "consents to share audio in A's room", func(_ *world, s subject) probe { return put(ch(s)+"/voice/companion/audio", companionAudio) }),
		// The consent naming the person as the publisher (issue #1853): the same
		// refusals, for the same subjects, as the consent without the field.
		byChannel("PUT /v1/channels/{channel}/voice/companion/audio", "consents to share audio published by the person in A's room", func(_ *world, s subject) probe {
			return put(ch(s)+"/voice/companion/audio", companionAudioPerson)
		}),
		byChannel("DELETE /v1/channels/{channel}/voice/companion/audio", "withdraws share audio in A's room", func(_ *world, s subject) probe { return del(ch(s) + "/voice/companion/audio") }),
		byChannel("GET /v1/channels/{channel}/voice", "reads A's voice presence", func(_ *world, s subject) probe { return get(ch(s) + "/voice") }),
		// The presence version (issue #1483): v2 is refused exactly as v1 is,
		// and a version nobody serves is 400 before the channel is looked at,
		// the same for A's channel and for one that never existed.
		byChannel("GET /v1/channels/{channel}/voice", "reads A's voice presence as v2", func(_ *world, s subject) probe {
			return get(ch(s) + "/voice?" + schema.VoicePresenceSchemaParam + "=" + schema.VoicePresenceSchemaV2)
		}),
		{route: "GET /v1/channels/{channel}/voice", what: "reads A's voice presence with a schema nobody serves", pick: aChannel, want: answer{http.StatusBadRequest, "invalid_request"},
			probe: func(_ *world, s subject) probe {
				return get(ch(s) + "/voice?" + schema.VoicePresenceSchemaParam + "=bogus")
			}},
		byChannel("GET /v1/voice/ws", "opens the voice presence socket of A's channel as v2", func(_ *world, s subject) probe {
			return sock("/v1/voice/ws", s.name, url.Values{schema.VoicePresenceSchemaParam: {schema.VoicePresenceSchemaV2}}, false)
		}),
		byChannel("GET /v1/voice/ws", "opens the voice presence socket of A's channel as v2 with a ticket", func(_ *world, s subject) probe {
			return sock("/v1/voice/ws", s.name, url.Values{schema.VoicePresenceSchemaParam: {schema.VoicePresenceSchemaV2}}, true)
		}),
		{route: "GET /v1/voice/ws", what: "opens the voice presence socket of A's channel with a schema nobody serves", pick: aChannel, want: answer{http.StatusBadRequest, "invalid_request"},
			probe: func(_ *world, s subject) probe {
				return sock("/v1/voice/ws", s.name, url.Values{schema.VoicePresenceSchemaParam: {"bogus"}}, false)
			}},

		// Sessions, runs and interventions.
		own("POST /v1/sessions", "opens a session of her own", func(*world, subject) probe {
			return post("/v1/sessions", schema.CreateSessionRequestV1{Client: "bravo-matrix"})
		}),
		{route: "POST /v1/sessions/{id}/heartbeat", what: "keeps A's agent's session alive", pick: aSession, want: answer{http.StatusNotFound, "session_not_found"},
			probe: func(_ *world, s subject) probe { return post("/v1/sessions/"+id(s.id)+"/heartbeat", nil) }},
		{route: "DELETE /v1/sessions/{id}", what: "ends A's agent's session", pick: aSession, want: answer{http.StatusNotFound, "session_not_found"},
			probe: func(_ *world, s subject) probe { return del("/v1/sessions/" + id(s.id)) }},
		byChannel("GET /v1/sessions", "reads A's channel's roster", func(_ *world, s subject) probe { return get("/v1/sessions?channel=" + url.QueryEscape(s.name)) }),
		{route: "POST /v1/sessions/{id}/runs", what: "starts a run on A's agent's session", pick: aSession, want: answer{http.StatusForbidden, schema.ErrorCodeAgentRequired},
			probe: func(w *world, s subject) probe {
				return post("/v1/sessions/"+id(s.id)+"/runs", schema.CreateRunRequestV1{Channel: bChannel(w), Task: "t"})
			}},
		{route: "POST /v1/runs/{id}/state", what: "sets the state of A's run", pick: aRun, want: answer{http.StatusNotFound, "run_not_found"},
			probe: func(_ *world, s subject) probe {
				return post("/v1/runs/"+id(s.id)+"/state", schema.SetRunStateRequestV1{State: schema.RunStateCompleted})
			}},
		{route: "POST /v1/runs/{id}/activity", what: "adds activity to A's run", pick: aRun, want: answer{http.StatusNotFound, "run_not_found"},
			probe: func(_ *world, s subject) probe {
				return post("/v1/runs/"+id(s.id)+"/activity", schema.AppendActivityRequestV1{Kind: schema.ActivityKindRunStarted, Summary: "s"})
			}},
		{route: "GET /v1/runs/{id}", what: "reads A's run", pick: aRun, want: answer{http.StatusNotFound, "run_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v1/runs/" + id(s.id)) }},
		byChannel("GET /v1/runs", "lists A's channel's runs", func(_ *world, s subject) probe { return get("/v1/runs?channel=" + url.QueryEscape(s.name)) }),
		{route: "GET /v1/runs", what: "lists her own channel's runs of A's agent's session", pick: aSession, own: true,
			probe: func(w *world, s subject) probe {
				return get("/v1/runs?channel=" + bChannel(w) + "&session=" + id(s.id))
			}},
		{route: "GET /v1/runs/{id}/activity", what: "reads A's run's activity", pick: aRun, want: answer{http.StatusNotFound, "run_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v1/runs/" + id(s.id) + "/activity") }},
		{route: "POST /v1/runs/{id}/interventions", what: "asks A's run to stop", pick: aRun, want: answer{http.StatusNotFound, "run_not_found"},
			probe: func(_ *world, s subject) probe {
				return post("/v1/runs/"+id(s.id)+"/interventions", schema.CreateInterventionRequestV1{Kind: schema.InterventionKindMessage, Body: "stop"})
			}},
		{route: "GET /v1/runs/{id}/interventions", what: "reads A's run's interventions", pick: aRun, want: answer{http.StatusNotFound, "run_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v1/runs/" + id(s.id) + "/interventions") }},
		{route: "GET /v1/interventions/{id}", what: "reads A's intervention", pick: aIntervention, want: answer{http.StatusNotFound, "intervention_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v1/interventions/" + id(s.id)) }},
		{route: "GET /v1/sessions/{id}/interventions", what: "polls A's agent's session for interventions", pick: aSession, want: answer{http.StatusNotFound, "session_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v1/sessions/" + id(s.id) + "/interventions") }},
		{route: "POST /v1/interventions/{id}/ack", what: "answers A's intervention", pick: aIntervention, want: answer{http.StatusNotFound, "intervention_not_found"},
			probe: func(_ *world, s subject) probe {
				return post("/v1/interventions/"+id(s.id)+"/ack", schema.AckInterventionRequestV1{State: schema.InterventionStateAcknowledged})
			}},

		// Read state.
		own("GET /v1/read-state", "reads her read state", func(*world, subject) probe { return get("/v1/read-state") }),
		byChannel("PUT /v1/channels/{channel}/read-state", "marks A's channel read", func(w *world, s subject) probe {
			return put(ch(s)+"/read-state", schema.MarkReadRequestV1{LastReadID: 1})
		}),
		// The mark is stored as the smaller of the number given and the newest
		// message B can see in her channel: a number, never looked up, so the
		// answer is the same whether or not A has a message by that id, and
		// a ghost id (larger than any) is no comparison. checkReadClamp
		// checks that rule instead.
		{route: "PUT /v1/channels/{channel}/read-state", what: "marks her own channel read up to A's message", pick: aMessage, own: true,
			noGhost: "the mark is min(the number given, B's newest message): the number is never looked up",
			after:   checkReadClamp,
			probe: func(w *world, s subject) probe {
				return put("/v1/channels/"+bChannel(w)+"/read-state", schema.MarkReadRequestV1{LastReadID: s.id})
			}},

		// Acting as an A member on B's own channel and approval: the server
		// binds the actor to the caller or refuses, and never acts as A.
		{route: "POST /v0/channels/{channel}/messages", what: "posts in her own channel as an A member (v0)", pick: aMember, onBehalf: true,
			probe: func(w *world, s subject) probe {
				return post("/v0/channels/"+bChannel(w)+"/messages", schema.PostMessageRequest{AuthorID: s.id, Body: "as someone else"})
			}},
		{route: "POST /v1/channels/{channel}/messages", what: "posts in her own channel as an A member (v1)", pick: aMember, onBehalf: true,
			probe: func(w *world, s subject) probe {
				return post("/v1/channels/"+bChannel(w)+"/messages", schema.PostMessageRequestV1{AuthorID: s.id, Body: "as someone else"})
			}},
		{route: "POST /v2/channels/{channel}/messages", what: "posts in her own channel as an A member (v2)", pick: aMember, onBehalf: true,
			probe: func(w *world, s subject) probe {
				return post("/v2/channels/"+bChannel(w)+"/messages", schema.PostMessageRequestV2{AuthorID: s.id, Body: "as someone else"})
			}},
		{route: "POST /v1/approvals", what: "raises an approval in her own channel as an A member", pick: aMember, onBehalf: true,
			probe: func(w *world, s subject) probe {
				return post("/v1/approvals", schema.CreateApprovalRequestV1{RequesterID: s.id, ChannelID: w.b.chanIDs[0], Title: "t", Body: "b",
					Options:  []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}},
					Deadline: schema.NewTimestamp(time.Now().Add(time.Hour))})
			}},
		{route: "POST /v1/approvals/{id}/decisions", what: "decides B's approval as an A member", pick: aMember, onBehalf: true,
			probe: func(w *world, s subject) probe {
				return post("/v1/approvals/"+id(w.b.approval)+"/decisions", schema.CastDecisionRequestV1{PrincipalID: s.id, OptionID: "no", Reason: "r"})
			}},

		// Principals, manifests and credentials: operators (or the principal).
		operator("PUT /v1/principals/{id}/manifest", "writes A's agent's manifest", aAgent, func(_ *world, s subject) probe {
			return put("/v1/principals/"+id(s.id)+"/manifest", schema.PutAgentManifestRequestV1{DisplayName: "x", Tier: schema.AgentTierA})
		}),
		operator("GET /v1/principals/{id}/manifest", "reads A's agent's manifest", aAgent, func(_ *world, s subject) probe {
			return get("/v1/principals/" + id(s.id) + "/manifest")
		}),
		// Agent sponsors (issue #3148): only an owner moves one.
		operator("PUT /v1/principals/{id}/sponsor", "moves A's agent's sponsor", aAgent, func(w *world, s subject) probe {
			return put("/v1/principals/"+id(s.id)+"/sponsor", schema.PutAgentSponsorRequestV1{SponsorID: w.a.people[0].id})
		}),
		// Agent scope re-approval (issue #3151). The settings are an
		// operator's (manage_members to read, change_server_settings to
		// write); the list is the caller's own; and an apply names a request
		// that is not the prober's, which reads as none
		// (internal/server/agent_scope_requests_test.go has the real chain).
		operator("GET /v1/agents/settings", "reads the agent-scope settings", nil, func(*world, subject) probe { return get("/v1/agents/settings") }),
		operator("PUT /v1/agents/settings", "names A's channel as the agent-scope approval channel", aChannel, func(_ *world, s subject) probe {
			ch := s.id
			return put("/v1/agents/settings", schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &ch})
		}),
		own("GET /v1/agents/scope-requests", "lists her agent scope requests", func(*world, subject) probe { return get("/v1/agents/scope-requests") }),
		{route: "POST /v1/agents/scope-requests/{id}/apply", what: "applies a scope request that is not hers", want: answer{http.StatusNotFound, schema.ErrorCodeAgentScopeRequestNotFound},
			probe: func(*world, subject) probe { return post("/v1/agents/scope-requests/1/apply", nil) }},
		// Bot profiles (issue #2925): written and read by a holder of
		// manage_members; the disclosure is for whoever shares a channel
		// with the bot, so B is told what an unknown id is told.
		operator("PUT /v1/principals/{id}/bot-profile", "makes A's agent a server bot", aAgent, func(_ *world, s subject) probe {
			return put("/v1/principals/"+id(s.id)+"/bot-profile", schema.PutBotProfileRequestV1{Enabled: true,
				ProviderAdapter: schema.BotAdapterOllama, ProviderEndpoint: "http://127.0.0.1:11434/",
				ProviderLocality: schema.BotLocalitySelfHosted, Model: "m"})
		}),
		operator("GET /v1/principals/{id}/bot-profile", "reads A's agent's bot profile", aAgent, func(_ *world, s subject) probe {
			return get("/v1/principals/" + id(s.id) + "/bot-profile")
		}),
		{route: "GET /v1/bots/{id}", what: "reads A's agent's bot disclosure", pick: aAgent, want: answer{http.StatusNotFound, "bot_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v1/bots/" + id(s.id)) }},
		operator("POST /v1/principals/{id}/credentials", "issues a credential for an A member", aMember, func(_ *world, s subject) probe {
			return post("/v1/principals/"+id(s.id)+"/credentials", schema.CreateCredentialRequestV1{Label: "x"})
		}),
		operator("GET /v1/principals/{id}/credentials", "lists an A member's credentials", aMember, func(_ *world, s subject) probe {
			return get("/v1/principals/" + id(s.id) + "/credentials")
		}),
		operator("POST /v1/credentials/{credential_id}/rotate", "rotates an A member's credential", aCredential, func(_ *world, s subject) probe {
			return post("/v1/credentials/"+id(s.id)+"/rotate", nil)
		}),
		{route: "POST /v1/credentials/{credential_id}/renew", what: "renews an A member's fixed-expiry credential", pick: aFixedCredential, want: operatorOnly,
			after: func(w *world, _ api) error { return w.checkCredentialExpiry(w.a.fixedCredential) },
			probe: func(_ *world, s subject) probe {
				return post("/v1/credentials/"+id(s.id)+"/renew", schema.RenewCredentialRequestV1{ExpiresAt: schema.NewTimestamp(time.Now().Add(3 * time.Hour))})
			}},
		operator("DELETE /v1/credentials/{credential_id}", "revokes an A member's credential", aCredential, func(_ *world, s subject) probe {
			return del("/v1/credentials/" + id(s.id))
		}),
		{route: "DELETE /v1/credentials/current", what: "signs out (her spare credential)", spare: true, own: true,
			probe: func(*world, subject) probe { return del("/v1/credentials/current") }},
		// Her own sign-ins (issue #496): the list holds hers alone, and an A
		// member's credential id is ended no more than one never issued.
		{route: "GET /v1/credentials/mine", what: "lists her own sign-ins", own: true, after: checkOwnSignIns,
			probe: func(*world, subject) probe { return get("/v1/credentials/mine") }},
		{route: "DELETE /v1/credentials/mine/{id}", what: "ends an A member's sign-in", pick: aCredential,
			want:  answer{http.StatusNotFound, "credential_not_found"},
			probe: func(_ *world, s subject) probe { return del("/v1/credentials/mine/" + id(s.id)) }},
		// End visit (issue #705): only a guest has a visit, and no B member
		// is one; the route names nothing of A's.
		{route: "POST /v1/guest/end", what: "ends a guest visit she does not have",
			want:  answer{http.StatusForbidden, schema.ErrorCodeNotAGuest},
			probe: func(*world, subject) probe { return post("/v1/guest/end", nil) }},
		// Create an account during a visit (issue #711): only a guest
		// converts, and no B member is one, so A's sign-in link presented as
		// a conversion permit is refused before it is looked at, the same
		// bytes as for a code nobody was given.
		{route: "POST /v1/guest/convert", what: "creates an account with an A member's sign-in link as her permit", pick: aSignInCode,
			want: answer{http.StatusForbidden, schema.ErrorCodeNotAGuest},
			probe: func(_ *world, s subject) probe {
				return post("/v1/guest/convert", schema.ConvertGuestRequestV1{Name: "a-name-of-her-own", Password: proberPassword, Permit: s.name})
			}},
		// Guest entry (issue #710). The front door answers anyone with the
		// server's label and what it offers, nothing of A's (the entry routes
		// are the newcomers' rows, guestrows.go). The operator's guest routes
		// are operators'.
		own("GET /v1/join", "reads the front door", func(*world, subject) probe { return get("/v1/join") }),
		operator("GET /v1/join/settings", "reads the joining settings", nil, func(*world, subject) probe { return get("/v1/join/settings") }),
		operator("PUT /v1/join/settings", "opens the bare address to accounts in A's channel", aChannel, func(_ *world, s subject) probe {
			mode := schema.OpenJoiningAccount
			return put("/v1/join/settings", schema.PutJoinSettingsRequestV1{OpenJoining: &mode, OpenChannels: &[]string{s.name}})
		}),
		operator("GET /v1/temporary-rooms/settings", "reads the temporary-room settings", nil, func(*world, subject) probe { return get("/v1/temporary-rooms/settings") }),
		operator("PUT /v1/temporary-rooms/settings", "turns temporary rooms on", nil, func(*world, subject) probe {
			return put("/v1/temporary-rooms/settings", schema.PutTemporaryRoomSettingsRequestV1{Enabled: ptr(true)})
		}),
		operator("GET /v1/temporary-rooms/{id}/messages", "reads A's channel as if it were a closed room", aChannel, func(_ *world, s subject) probe {
			return get("/v1/temporary-rooms/" + id(s.id) + "/messages")
		}),
		operator("GET /v1/guests", "lists the guest visits", nil, func(*world, subject) probe { return get("/v1/guests") }),
		operator("POST /v1/guests/{id}/end", "ends an A member's visit", aMember, func(_ *world, s subject) probe {
			return post("/v1/guests/"+id(s.id)+"/end", nil)
		}),
		operator("POST /v1/guests/end", "ends every guest visit from A's open link", aOpenLink, func(_ *world, s subject) probe {
			dry := false
			return post("/v1/guests/end", schema.EndGuestsRequestV1{DryRun: &dry, InviteID: s.id})
		}),
		operator("POST /v1/guests/{id}/conversion-permit", "lets an A member's visit create an account", aMember, func(_ *world, s subject) probe {
			return post("/v1/guests/"+id(s.id)+"/conversion-permit", schema.CreateConversionPermitRequestV1{})
		}),
		operator("POST /v1/principals/{id}/disable", "disables an A member", aMember, func(_ *world, s subject) probe {
			return post("/v1/principals/"+id(s.id)+"/disable", nil)
		}),
		operator("POST /v1/principals/{id}/enable", "enables an A member", aMember, func(_ *world, s subject) probe {
			return post("/v1/principals/"+id(s.id)+"/enable", nil)
		}),
		operator("POST /v1/principals/{id}/hide", "hides an A member", aMember, func(_ *world, s subject) probe {
			return post("/v1/principals/"+id(s.id)+"/hide", nil)
		}),
		operator("POST /v1/principals/hide", "hides everyone from A's open link", aOpenLink, func(_ *world, s subject) probe {
			return post("/v1/principals/hide", schema.HidePrincipalsRequestV1{InviteID: s.id})
		}),
		operator("GET /v1/principals", "lists the principals", nil, func(*world, subject) probe { return get("/v1/principals") }),
		operator("GET /v1/principals", "reads A's upload storage", aMemberName, func(_ *world, s subject) probe {
			return get("/v1/principals?name_prefix=" + url.QueryEscape(s.name))
		}),
		{route: "POST /v1/principals/{id}/credentials/revoke-all", what: "signs an A member out everywhere", pick: aMember,
			want: answer{http.StatusForbidden, "forbidden"},
			probe: func(_ *world, s subject) probe {
				return post("/v1/principals/"+id(s.id)+"/credentials/revoke-all", nil)
			}},
		// The owner's revoke-all of what someone issued to others (issue
		// #1024, ADR-014 O13) is an owner route: a member is refused as on
		// any other.
		operator("POST /v1/principals/{id}/issued/revoke-all", "revokes what an A member issued to others", aMember, func(_ *world, s subject) probe {
			return post("/v1/principals/"+id(s.id)+"/issued/revoke-all", nil)
		}),
		operator("GET /v1/audit", "reads the audit log", nil, func(*world, subject) probe { return get("/v1/audit") }),
		// The permission audit view (issue #3253) has the audit export's
		// guard: a member is refused as on the export.
		operator("GET /v1/audit/permissions", "reads the permission audit view", nil, func(*world, subject) probe { return get("/v1/audit/permissions") }),
		// The permissions document (issue #1015): a member neither reads the
		// matrix nor changes it (ADR-014 O10); the restricted operator's
		// rows are restricted.go's.
		operator("GET /v1/permissions", "reads the permissions document", nil, func(*world, subject) probe { return get("/v1/permissions") }),
		operator("PUT /v1/permissions", "turns a permission on for members", nil, func(*world, subject) probe {
			return put("/v1/permissions", schema.PutPermissionsRequestV1{Revision: 1,
				Changes: []schema.PermissionChangeV1{{Permission: schema.PermCreatePrivateChannels, Role: schema.PermissionRoleMember, Granted: true}}})
		}),
		// The owner's setup choice (Permissions V2 B1b, issue #2675): an
		// owner's alone; the owner makes it in the personal-preset phase.
		operator("PUT /v1/permissions/setup", "makes the server's setup choice", nil, func(*world, subject) probe {
			return put("/v1/permissions/setup", schema.PermissionsSetupRequestV1{Choice: schema.SetupChoiceRestricted, Revision: 1})
		}),
		operator("POST /v1/hooks", "makes a hook into A's channel", aChannel, func(w *world, s subject) probe {
			return post("/v1/hooks", schema.CreateHookRequest{Channel: s.name, Principal: w.prober.id})
		}),
		operator("GET /v1/hooks", "lists the hooks", nil, func(*world, subject) probe { return get("/v1/hooks") }),
		operator("DELETE /v1/hooks/{id}", "revokes a hook", nil, func(*world, subject) probe { return del("/v1/hooks/1") }),

		// Invites.
		// The v1 route makes nothing for anyone (issues #990, #1134): the kind
		// is retired, and the answer is the same for a member, an operator,
		// A's channel and a ghost.
		{route: "POST /v1/invites", what: "invites someone to A's channel", pick: aChannel,
			want: answer{http.StatusConflict, schema.ErrorCodeInviteKindRetired}, mayNot: answer{http.StatusConflict, schema.ErrorCodeInviteKindRetired},
			probe: func(_ *world, s subject) probe {
				return post("/v1/invites", schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{s.name}})
			}},
		// Member links (issue #985). A member without manage_channels who names
		// a landing channel gets one answer for A's private channel and for one
		// that never existed (the ghost row), and a tester whose brake is off
		// is told so, whatever channel it names.
		{route: "POST /v2/invites", what: "makes a link landing in A's channel", pick: aChannel,
			want: answer{http.StatusForbidden, schema.ErrorCodeInviteGrantExceedsInviter}, mayNot: answer{http.StatusForbidden, schema.ErrorCodeInviteNotAllowed},
			probe: func(_ *world, s subject) probe {
				return post("/v2/invites", schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, LandingChannels: []string{s.name}})
			}},
		own("GET /v2/invites", "lists her links", func(*world, subject) probe { return get("/v2/invites") }),
		// Member link requests (issue #2949). The world names no
		// link-request channel, so asking is refused alike for everyone
		// before anything is read; the list is the caller's own; and a claim
		// names a request that is not the prober's, which reads as none
		// (internal/server/link_requests_test.go has a member claiming
		// another's real request).
		{route: "POST /v2/invites/requests", what: "asks for a member link", want: answer{http.StatusConflict, schema.ErrorCodeLinkRequestsOff},
			probe: func(*world, subject) probe {
				return post("/v2/invites/requests", schema.CreateMemberLinkRequestRequestV1{Note: "for a friend"})
			}},
		own("GET /v2/invites/requests", "lists her link requests", func(*world, subject) probe { return get("/v2/invites/requests") }),
		{route: "POST /v2/invites/requests/{id}/claim", what: "claims a link request that is not hers", want: answer{http.StatusNotFound, schema.ErrorCodeLinkRequestNotFound},
			probe: func(*world, subject) probe { return post("/v2/invites/requests/1/claim", nil) }},
		// The joiners of a link are its maker's and the operators': B's member
		// gets the answer of an id that never existed, for a member link, a
		// legacy open link and a legacy personal invite alike.
		{route: "GET /v2/invites/{id}/joiners", what: "lists who joined through A's member link", pick: aMemberLink, want: answer{http.StatusNotFound, schema.ErrorCodeInviteNotFound},
			probe: func(_ *world, s subject) probe { return get("/v2/invites/" + id(s.id) + "/joiners") }},
		{route: "GET /v2/invites/{id}/joiners", what: "lists who joined through A's open link", pick: aOpenLink, want: answer{http.StatusNotFound, schema.ErrorCodeInviteNotFound},
			probe: func(_ *world, s subject) probe { return get("/v2/invites/" + id(s.id) + "/joiners") }},
		{route: "GET /v2/invites/{id}/joiners", what: "lists who joined through an A tester's personal invite", pick: aPersonal, want: answer{http.StatusNotFound, schema.ErrorCodeInviteNotFound},
			probe: func(_ *world, s subject) probe { return get("/v2/invites/" + id(s.id) + "/joiners") }},
		// A holder of a member link's code is shown the inviter's name, the
		// server's and the default channels, and nothing else (design §3.3).
		{route: "POST /v2/invites/preview", what: "previews A's member link", own: true, noGhost: "the preview is the code holder's, by design",
			pick: func(w *world) subject { return subject{kind: "principal", name: w.a.people[0].name} },
			probe: func(w *world, _ subject) probe {
				return post("/v2/invites/preview", schema.InvitePreviewRequestV1{Code: w.a.memberLinkCode})
			},
			inspect: func(w *world, _ api, body []byte) error { return w.checkMemberLinkPreview(body) }},
		own("GET /v1/invites", "lists her invites", func(*world, subject) probe { return get("/v1/invites") }),
		{route: "DELETE /v1/invites/{id}", what: "closes A's open link", pick: aOpenLink, want: answer{http.StatusNotFound, schema.ErrorCodeInviteNotFound},
			probe: func(_ *world, s subject) probe { return del("/v1/invites/" + id(s.id)) }},
		{route: "DELETE /v1/invites/{id}", what: "closes an A tester's personal invite", pick: aPersonal, want: answer{http.StatusNotFound, schema.ErrorCodeInviteNotFound},
			probe: func(_ *world, s subject) probe { return del("/v1/invites/" + id(s.id)) }},
		operator("GET /v1/invites/{id}/principals", "lists who joined through A's open link", aOpenLink, func(_ *world, s subject) probe {
			return get("/v1/invites/" + id(s.id) + "/principals")
		}),
		operator("POST /v1/invites/{id}/disable-joiners", "disables everyone from A's open link", aOpenLink, func(_ *world, s subject) probe {
			return post("/v1/invites/"+id(s.id)+"/disable-joiners", schema.DisableJoinersRequestV1{DryRun: true})
		}),
		operator("POST /v1/principals/{id}/disable-invitees", "disables an A tester's invitees", aMember, func(_ *world, s subject) probe {
			return post("/v1/principals/"+id(s.id)+"/disable-invitees", schema.DisableInviteesRequestV1{DryRun: true})
		}),
		operator("PUT /v1/principals/{id}/invite-permission", "takes an A tester's right to invite", aMember, func(_ *world, s subject) probe {
			return put("/v1/principals/"+id(s.id)+"/invite-permission", schema.InvitePermissionRequestV1{})
		}),
		operator("PUT /v1/principals/{id}/voice-permission", "switches an A tester's voice off", aMember, func(_ *world, s subject) probe {
			return put("/v1/principals/"+id(s.id)+"/voice-permission", schema.VoicePermissionRequestV1{VoiceAllowed: false})
		}),
		operator("GET /v1/invites/settings", "reads the invite settings", nil, func(*world, subject) probe { return get("/v1/invites/settings") }),
		operator("PUT /v1/invites/settings", "pauses invites", nil, func(*world, subject) probe {
			return put("/v1/invites/settings", schema.InviteSettingsV1{Paused: true})
		}),

		// Sign-in links (issue #493): an operator's.
		operator("POST /v1/principals/{id}/sign-in-links", "makes a sign-in link for an A member", aMember, func(_ *world, s subject) probe {
			return post("/v1/principals/"+id(s.id)+"/sign-in-links", schema.CreateSignInLinkRequestV1{})
		}),
		operator("DELETE /v1/sign-in-links/{id}", "closes an A member's sign-in link", aSignInLink, func(_ *world, s subject) probe {
			return del("/v1/sign-in-links/" + id(s.id))
		}),

		// Problem reports.
		own("POST /v1/reports", "reports a problem", func(w *world, _ subject) probe {
			return post("/v1/reports", schema.CreateProblemReportRequestV1{Did: "d", Expected: "e", Happened: "h", Often: schema.ProblemReportOftenOnce,
				Client: schema.ProblemReportClientV1{Name: "isolation-check", Version: "0.0.0", Platform: "linux"}, Diagnostics: []schema.DiagnosticEventV1{}})
		}),
		operator("GET /v1/reports", "lists the reports", nil, func(*world, subject) probe { return get("/v1/reports") }),
		operator("GET /v1/reports/{id}", "reads A's report", aReport, func(_ *world, s subject) probe { return get("/v1/reports/" + id(s.id)) }),
		operator("PUT /v1/reports/{id}", "files A's report", aReport, func(_ *world, s subject) probe {
			return put("/v1/reports/"+id(s.id), schema.UpdateProblemReportRequestV1{State: schema.ProblemReportStateFiled, Issue: "https://example.invalid/1"})
		}),

		// Approvals: a B member can neither see nor decide A's.
		{route: "POST /v1/approvals", what: "raises an approval in A's channel", pick: aChannel, want: answer{http.StatusBadRequest, "channel_not_found"},
			probe: func(w *world, s subject) probe {
				return post("/v1/approvals", schema.CreateApprovalRequestV1{RequesterID: w.prober.id, ChannelID: s.id, Title: "t", Body: "b",
					Options:  []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}},
					Deadline: schema.NewTimestamp(time.Now().Add(time.Hour))})
			}},
		own("GET /v1/approvals", "lists the open approvals", func(*world, subject) probe { return get("/v1/approvals") }),
		// The admin door (issue #1330): a member reads the catalog as it
		// applies to them, holds nothing that lets it act on A's member, and
		// runs no approval but its own agent's, the same for a ghost.
		{route: "GET /v1/admin/actions", what: "reads the admin catalog", own: true,
			probe: func(*world, subject) probe { return get("/v1/admin/actions") }},
		{route: "POST /v1/admin/actions", what: "asks the admin door to disable A's member", pick: aMember, want: answer{http.StatusForbidden, "forbidden"},
			probe: func(_ *world, s subject) probe { return post("/v1/admin/actions", disableThrough(s.id)) }},
		{route: "POST /v1/admin/actions", what: "asks the admin door for A's upload storage", pick: aMemberName, want: operatorOnly,
			probe: func(_ *world, s subject) probe { return post("/v1/admin/actions", listUploadStorage(s.name)) }},
		{route: "POST /v1/admin/actions/{approval_id}/run", what: "runs A's approval through the admin door", pick: aApproval, want: answer{http.StatusNotFound, "approval_not_found"},
			probe: func(_ *world, s subject) probe { return post("/v1/admin/actions/"+id(s.id)+"/run", nil) }},
		{route: "GET /v1/approvals/{id}", what: "reads A's approval", pick: aApproval, want: answer{http.StatusNotFound, "approval_not_found"},
			probe: func(_ *world, s subject) probe { return get("/v1/approvals/" + id(s.id)) }},
		{route: "POST /v1/approvals/{id}/decisions", what: "decides A's approval", pick: aApproval, want: answer{http.StatusNotFound, "approval_not_found"},
			probe: func(w *world, s subject) probe {
				return post("/v1/approvals/"+id(s.id)+"/decisions", schema.CastDecisionRequestV1{PrincipalID: w.prober.id, OptionID: "yes", Reason: "r"})
			}},

		// Device links (issue #712): a member's own, and nothing of A's is
		// named by making or listing one. B holds no recent proof of a
		// password, so making one is refused before anything is written; her
		// list holds nothing of A's; and closing A's link by its id as if it
		// were hers is the answer for an id never issued.
		{route: "POST /v1/sign-in-links/mine", what: "makes a device link without a recent proof of her password",
			want: answer{http.StatusForbidden, schema.ErrorCodeReauthRequired},
			probe: func(*world, subject) probe {
				return post("/v1/sign-in-links/mine", schema.CreateDeviceLinkRequestV1{Label: "prober's phone"})
			}},
		own("GET /v1/sign-in-links/mine", "lists her device links", func(*world, subject) probe { return get("/v1/sign-in-links/mine") }),
		{route: "DELETE /v1/sign-in-links/mine/{id}", what: "closes an A member's sign-in link as a device link of her own", pick: aSignInLink,
			want:  answer{http.StatusNotFound, schema.ErrorCodeSignInLinkNotFound},
			probe: func(_ *world, s subject) probe { return del("/v1/sign-in-links/mine/" + id(s.id)) }},
		// Operator sign-in and setup (issue #709). A challenge is bound to
		// the operator and the address it was issued to, and a setup token is
		// made on the host and printed there: B holds neither of A's, and a
		// made-up one answers the one auth_failed or setup_token_invalid,
		// naming nobody. The TOTP enrolment is for a setup-scoped credential,
		// which B's are not: setup_on_host, whatever she sends.
		{route: "POST /v1/login/totp", what: "completes an operator's sign-in with a challenge nobody gave her",
			want: answer{http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
			probe: func(*world, subject) probe {
				return post("/v1/login/totp", schema.TOTPLoginRequestV1{Challenge: schema.PendingLoginPrefix + strings.Repeat("A", 43), Code: "123456"})
			}},
		{route: "POST /v1/setup/redeem", what: "redeems an operator's setup token nobody gave her",
			want: answer{http.StatusNotFound, schema.ErrorCodeSetupTokenInvalid},
			probe: func(*world, subject) probe {
				return post("/v1/setup/redeem", schema.RedeemSetupTokenRequestV1{Token: schema.SetupTokenPrefix + strings.Repeat("A", 43)})
			}},
		{route: "POST /v1/totp/enroll", what: "enrols a second factor on her own credential",
			want:  answer{http.StatusForbidden, schema.ErrorCodeSetupOnHost},
			probe: func(*world, subject) probe { return post("/v1/totp/enroll", nil) }},
		{route: "POST /v1/totp/confirm", what: "confirms a second factor on her own credential",
			want: answer{http.StatusForbidden, schema.ErrorCodeSetupOnHost},
			probe: func(*world, subject) probe {
				return post("/v1/totp/confirm", schema.ConfirmTOTPRequestV1{Code: "123456"})
			}},
		{route: "POST /v1/totp/remove", what: "removes a second factor from her own credential (issue #3093)",
			want: answer{http.StatusForbidden, "forbidden"},
			probe: func(*world, subject) probe {
				return post("/v1/totp/remove", schema.RemoveTOTPRequestV1{Password: "a long enough passphrase", Code: "123456"})
			}},
	}
}

// exempt are the routes with no row, and why, each with the test of its own
// authentication. Each is a route no group owns anything behind. (The entry
// and code routes were here while every request of the run came from one
// address and shared one redemption allowance; they are the newcomers' rows
// now, each from an address of its own: entryRows, guestrows.go.)
var exempt = map[string]string{
	"GET /get-conch":           "takes no credential and answers the same to everyone: the public download page, built from the server's own release tag and naming no member, channel or server data",
	"GET /get-conch/style.css": "takes no credential and answers the same to everyone: the download page's fixed stylesheet",
	"GET /healthz": "takes no credential and answers the same to everyone: the server's health and version " +
		"(internal/server/server_test.go TestHealthzOK; auth_test.go TestRouteTable holds it exempt)",
	"/mcp": "the agents' surface, with its own bearer authentication and the manifest and membership gates; no B member is an agent, " +
		"and a guest's credential is refused there (the guests' phase, guestrevoke.go checkMCPClosed: the one 401, the same as for a token nobody was issued; internal/server/mcp_test.go " +
		"TestMCPRejectsInvalidCredentialsIdentically for a person's credential, TestMCPRejectsDisabledAgent, mcp_audience_test.go TestMCPAudienceAuthorizationMatrix)",
	"GET /v1/bots/me": "answers only about the caller's own bot profile; a caller with none, as every B member, is told 404 bot_not_found " +
		"(internal/server/bot_profiles_test.go TestBotRouteAuthzMatrix, TestBotsMe)",
	"POST /v1/hooks/{token}": "authenticated by the hook's own URL token, which only an operator is shown " +
		"(internal/server/hooks_test.go TestHookIngestErrors; auth_test.go TestHookIngestExemptUnderRequired)",
	// Passkeys (issue #3084). The isolation run sets no passkey RP ID, so
	// every passkey route answers 503 passkeys_unavailable to everyone
	// before it reads anything, and no A member holds a passkey to aim at.
	// Rows belong here once the run turns passkeys on.
	"GET /.well-known/webauthn": "takes no credential and answers 404 to everyone, passkeys on or off " +
		"(internal/server/passkeys_test.go TestPasskeysOffAndWellKnown; auth_test.go TestRouteTable holds it exempt)",
	"POST /v1/passkeys/register/begin":  passkeysOffInIsolation + " (internal/server/store/passkeys_test.go TestRegisterPasskeyWho)",
	"POST /v1/passkeys/register/finish": passkeysOffInIsolation + "; a ceremony is bound to the sign-in that began it (internal/server/passkeys_test.go TestPasskeyRoutesEndToEnd)",
	"GET /v1/passkeys/mine":             passkeysOffInIsolation + "; lists only the caller's own (internal/server/passkeys_test.go TestPasskeyRoutesEndToEnd)",
	"PUT /v1/passkeys/mine/{id}":        passkeysOffInIsolation + "; another's id is 404 (internal/server/passkeys_test.go TestPasskeyRoutesEndToEnd)",
	"DELETE /v1/passkeys/mine/{id}":     passkeysOffInIsolation + "; another's id is 404 (internal/server/store/passkeys_test.go TestRemovePasskeyWho)",
	"GET /v1/principals/{id}/passkeys":  passkeysOffInIsolation + "; act_as_members or an owner, else 404 (internal/server/store/passkeys_test.go TestPrincipalPasskeysWho)",
	"DELETE /v1/passkeys/{id}":          passkeysOffInIsolation + "; act_as_members or an owner, else 404 (internal/server/store/passkeys_test.go TestRemovePasskeyWho)",
}

// passkeysOffInIsolation is why the passkey routes have no row yet.
const passkeysOffInIsolation = "passkeys are off in the isolation run (no RP ID): 503 passkeys_unavailable to every caller before anything is read"

// result is what one request was answered.
type result struct {
	status int
	body   []byte
	header http.Header
}

// send makes the request of p as a.
func (w *world) send(a api, p probe) (result, error) {
	if p.socket {
		path, rawQuery, _ := strings.Cut(p.path, "?")
		q, err := url.ParseQuery(rawQuery)
		if err != nil {
			return result{}, err
		}
		f, r, err := dialSocket(a, "a socket", path, q, p.ticket)
		if err != nil {
			return result{}, err
		}
		if f != nil {
			defer f.close()
			if p.frame == 0 {
				return result{status: http.StatusSwitchingProtocols}, nil
			}
			if err := waitFor(p.path+" to send its initial frames", 10*time.Second, func() (bool, string) {
				frames := len(f.received())
				return frames >= p.frame, fmt.Sprintf("%d of %d frames", frames, p.frame)
			}); err != nil {
				return result{}, err
			}
			frames := f.received()
			if path == personPath {
				if err := checkPersonHello(frames[0]); err != nil {
					return result{}, err
				}
			}
			return result{status: http.StatusSwitchingProtocols, body: frames[p.frame-1]}, nil
		}
		return result(r), nil
	}
	raw, contentType := p.raw, p.contentType
	if raw == nil && p.body != nil {
		encoded, err := json.Marshal(p.body)
		if err != nil {
			return result{}, err
		}
		raw, contentType = encoded, "application/json"
	}
	request := func() (result, error) {
		status, body, header, err := a.requestWith(p.method, p.path, contentType, raw, p.headers)
		return result{status: status, body: body, header: header}, err
	}
	if p.method == http.MethodPost && (p.path == recoveryCodesPath+"/redeem" || p.path == passwordResetPath) {
		// These attempts spend the caller address's redemption allowance.
		// Keep the prober's credential, but do not share that allowance with
		// the other matrix rows or another prober.
		a.addr = w.newAddr()
		res, _, _, err := w.retryEntry(a, p.method, p.path, request)
		return res, err
	}
	if p.method == http.MethodPost && p.path == recoveryRequestsPath {
		res, _, _, err := w.retryEntry(a, p.method, p.path, request)
		return res, err
	}
	return request()
}

// runMatrix runs every row as prober and returns how many requests it made.
// Every row runs; the failures are reported together.
func (w *world) runMatrix(prober *member, rows []row) (int, error) {
	w.prober = prober
	var failures []string
	n := 0
	for _, r := range rows {
		k, err := w.runRow(r)
		n += k
		if err != nil {
			failures = append(failures, fmt.Sprintf("  %s (%s %s): %v", r.route, prober.name, r.what, err))
		}
	}
	if len(failures) > 0 {
		return n, fmt.Errorf("%d of the matrix's rows failed:\n%s", len(failures), strings.Join(failures, "\n"))
	}
	return n, nil
}

// runRow runs one row and its ghost.
func (w *world) runRow(r row) (int, error) {
	as := w.prober.api
	if r.manager {
		as = w.b.people[0].api
	}
	if r.spare {
		spare, ok := w.spares[w.prober.id]
		if !ok {
			return 0, nil // a credential the row spends; this prober has none to spare
		}
		as = spare
	}
	var s subject
	var a asked
	if r.pick != nil {
		s = r.pick(w)
		if s.id != 0 {
			a.ids = []kindID{{s.kind, s.id}}
		}
		if s.name != "" {
			a.strs = []string{s.name}
		}
	}
	p := r.probe(w, s)
	if err := w.checkRoute(r.route, p); err != nil {
		return 0, err
	}
	got, err := w.send(as, p)
	if err != nil {
		return 1, err
	}
	if leaks := w.leaks(got.body, a); len(leaks) > 0 {
		return 1, fmt.Errorf("status %d, and the body holds %s", got.status, strings.Join(leaks, "; "))
	}
	if leaks := w.headerLeaks(got.header, a); len(leaks) > 0 {
		return 1, fmt.Errorf("status %d, and the response headers hold %s", got.status, strings.Join(leaks, "; "))
	}
	success := got.status >= 200 && got.status <= 299 || (p.socket && got.status == http.StatusSwitchingProtocols)
	switch {
	case r.onBehalf:
		if err := w.checkOnBehalf(got); err != nil {
			return 1, err
		}
		w.onBehalf = append(w.onBehalf, fmt.Sprintf("%s %d", r.route, got.status))
	case r.succeedsFor(w.prober):
		if !success {
			return 1, fmt.Errorf("status %d %s, want a success: the route answers about the caller alone", got.status, w.h.redact(lkit.Truncate(string(got.body), 200)))
		}
		if r.inspect != nil {
			if err := r.inspect(w, as, got.body); err != nil {
				return 1, err
			}
		}
	default:
		if err := checkRefusal(got, r.wantFor(w.prober), a); err != nil {
			return 1, err
		}
	}
	if r.after != nil {
		if err := r.after(w, as); err != nil {
			return 1, err
		}
	}
	if r.pick == nil || r.noGhost != "" || (r.onBehalf && success) {
		return 1, nil
	}
	// The same request about something that never existed.
	g := w.ghost()
	g.kind = s.kind
	ghost, err := w.send(as, r.probe(w, g))
	if err != nil {
		return 2, err
	}
	if ghost.status != got.status || !bytes.Equal(normalize(ghost.body, g), normalize(got.body, s)) {
		return 2, fmt.Errorf("the answer about A's object is %d %s, and about one that never existed %d %s: the difference tells B that A's exists",
			got.status, strings.TrimSpace(string(got.body)), ghost.status, strings.TrimSpace(string(ghost.body)))
	}
	return 2, nil
}

// checkRefusal requires the status and code of want, a body that is exactly
// an error document, and a message with no number but the one asked about.
func checkRefusal(got result, want answer, a asked) error {
	e, err := checkAnswer(got, want)
	if err != nil || e.Message == "" {
		return err
	}
	if extra := numbersBeyond(e.Message, a); len(extra) > 0 {
		return fmt.Errorf("the error message %q holds numbers %v beyond the one asked about", e.Message, extra)
	}
	return nil
}

// checkAnswer is checkRefusal without the numbers check, for a refusal of a
// rule's that may name its own bounds (a password's length) and names
// nothing of anyone's. It returns the error document.
func checkAnswer(got result, want answer) (schema.Error, error) {
	var e schema.Error
	if got.status != want.status {
		return e, fmt.Errorf("status %d %s, want %d %s", got.status, strings.TrimSpace(string(got.body)), want.status, want.code)
	}
	if got.body == nil && want.status == http.StatusSwitchingProtocols {
		return e, nil
	}
	dec := json.NewDecoder(bytes.NewReader(got.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return e, fmt.Errorf("status %d with a body that is not exactly an error document (%w): %s", got.status, err, strings.TrimSpace(string(got.body)))
	}
	if e.Code != want.code {
		return e, fmt.Errorf("status %d code %q (%q), want code %q", got.status, e.Code, e.Message, want.code)
	}
	return e, nil
}

// normalize sets aside the name and id a request named, so that the answers
// about A's object and the ghost can be compared.
func normalize(body []byte, s subject) []byte {
	out := body
	if s.name != "" {
		out = bytes.ReplaceAll(out, []byte(s.name), []byte("<asked>"))
	}
	if s.id != 0 {
		out = bytes.ReplaceAll(out, []byte(itoa(s.id)), []byte("<asked>"))
	}
	return out
}

// checkReadClamp is the read-state row's own check: a mark past every message
// is stored as the newest message B can see in the channel.
func checkReadClamp(w *world, a api) error { return readClampIn(w, a, w.b.main()) }

// checkOwnSignIns is the sign-in list's own check: what B is shown is exactly
// her live credentials as the operator sees them, with the one the request
// came with marked current. The marker scan has already found none of A's.
func checkOwnSignIns(w *world, a api) error {
	var mine schema.ListOwnCredentialsResponseV1
	if err := a.call(http.MethodGet, "/v1/credentials/mine", nil, &mine); err != nil {
		return err
	}
	var all schema.ListCredentialsResponseV1
	if err := w.op.call(http.MethodGet, fmt.Sprintf("/v1/principals/%d/credentials", w.prober.id), nil, &all); err != nil {
		return err
	}
	now := time.Now()
	var want []int64
	for _, c := range all.Credentials {
		if c.RevokedAt == nil && (c.ExpiresAt == nil || c.ExpiresAt.Time().After(now)) {
			want = append(want, c.ID)
		}
	}
	var got []int64
	var current []int64
	for _, c := range mine.Credentials {
		got = append(got, c.ID)
		if c.Current {
			current = append(current, c.ID)
		}
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("her sign-ins are listed as %v; her live credentials are %v", got, want)
	}
	if len(current) != 1 || current[0] != w.prober.credID {
		return fmt.Errorf("the sign-ins marked current are %v, want her own credential %d alone", current, w.prober.credID)
	}
	return nil
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// checkOnBehalf requires that a request naming an A member as the actor was
// refused with an error document, or succeeded with every actor in the
// answer being the caller.
func (w *world) checkOnBehalf(got result) error {
	if got.status < 200 || got.status > 299 {
		if got.status < 400 || got.status > 499 {
			return fmt.Errorf("status %d %s, want a refusal or a success bound to the caller", got.status, strings.TrimSpace(string(got.body)))
		}
		var e schema.Error
		dec := json.NewDecoder(bytes.NewReader(got.body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return fmt.Errorf("status %d with a body that is not exactly an error document (%w)", got.status, err)
		}
		return nil
	}
	var doc any
	if err := json.Unmarshal(got.body, &doc); err != nil {
		return err
	}
	actors := map[string]bool{"author_id": true, "requester_id": true, "principal_id": true}
	var wrong []string
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, c := range t {
				if n, ok := c.(float64); ok && actors[k] && int64(n) != w.prober.id {
					wrong = append(wrong, fmt.Sprintf("%s=%d", k, int64(n)))
				}
				walk(c)
			}
		case []any:
			for _, c := range t {
				walk(c)
			}
		}
	}
	walk(doc)
	if len(wrong) > 0 {
		return fmt.Errorf("the request succeeded acting as someone else: %s (the caller is %d)", strings.Join(wrong, ", "), w.prober.id)
	}
	return nil
}

// privateAnnouncementA prepares a private target while B's sockets are open.
// Only a joined member should learn the posting policy, on a refused write.
func (w *world) privateAnnouncementA() error {
	manager, ordinary := w.a.people[0], w.a.people[1]
	req := schema.CreateChannelRequestV1{Name: w.aName("announcement"), Visibility: schema.ChannelPrivate}
	var created schema.CreateChannelResponseV1
	if err := manager.api.call(http.MethodPost, "/v1/channels", req, &created); err != nil {
		return err
	}
	w.a.announcement = created.Channel
	channel := created.Channel
	w.marks.str("A's announcement channel name", channel.Name)
	w.marks.id("channel", "A's announcement channel id", channel.ID)
	member := ch(subject{name: channel.Name}) + "/members/" + id(ordinary.id)
	if err := w.op.call(http.MethodPut, member, nil, nil); err != nil {
		return err
	}
	mode := schema.ChannelPostingManagers
	settings := "/v1/channels/" + id(channel.ID) + "/settings"
	if err := w.op.call(http.MethodPut, settings, schema.ChannelSettingsRequestV1{Posting: &mode}, nil); err != nil {
		return err
	}
	attempt := post("/v2/channels/"+channel.Name+"/messages", schema.PostMessageRequestV2{Body: "announcement probe"})
	got, err := w.send(ordinary.api, attempt)
	if err != nil {
		return err
	}
	if _, err := checkAnswer(got, answer{http.StatusForbidden, schema.ErrorCodeChannelAnnouncementOnly}); err != nil {
		return err
	}
	return w.checkAnnouncementUnwritten()
}

func (w *world) checkAnnouncementUnwritten() error {
	path := "/v2/channels/" + w.a.announcement.Name + "/messages"
	var history schema.ListMessagesResponseV2
	if err := w.a.people[0].api.call(http.MethodGet, path, nil, &history); err != nil {
		return err
	}
	if len(history.Messages) != 0 {
		return fmt.Errorf("a refused announcement probe wrote %d messages", len(history.Messages))
	}
	return nil
}
