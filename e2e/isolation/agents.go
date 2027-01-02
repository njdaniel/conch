package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/mcpclient"
	"github.com/njdaniel/conch/pkg/schema"
)

// An agent of B's. A person is refused on the agent routes before anything is
// looked up, so the person's rows prove little about them. B's agent holds
// every capability and a grant on B's first channel, its own session there,
// and so reaches the lookups: these rows run as it, over REST (agentRows,
// through the matrix's own runner) and over MCP (mcpProbes).

// agentRows are the rows an agent reaches differently from a person.
func agentRows() []row {
	return slices.Concat(coreAgentRows(), reactionAgentRows(), editAgentRows(), botAgentRows(), dmAgentRows(), translationAgentRows(),
		recoveryPublicRows(aRecoveryCodeName), recoveryQueueRows(operatorOnly), credentialManagementRefusals(operatorOnly))
}

func coreAgentRows() []row {
	byChannel := func(route, what string, p func(w *world, s subject) probe) row {
		return row{route: route, what: what, pick: aChannel, probe: p, want: channelNotFound}
	}
	byID := func(route, what string, pick func(*world) subject, want answer, p func(w *world, s subject) probe) row {
		return row{route: route, what: what, pick: pick, probe: p, want: want}
	}
	sessionNotFound := answer{http.StatusNotFound, "session_not_found"}
	const personStream = "GET " + personPath
	// Agents keep no voice (ADR-004): occupancy is refused them, as presence
	// is, and the refusal is audited.
	noVoice := func(route, what string, p probe) row {
		return row{route: route, what: what, want: answer{http.StatusForbidden, "forbidden"}, after: checkAgentVoiceDenied(route),
			probe: func(*world, subject) probe { return p }}
	}
	runNotFound := answer{http.StatusNotFound, "run_not_found"}
	interNotFound := answer{http.StatusNotFound, "intervention_not_found"}
	return []row{
		recoveryCodeReadRefusal(answer{http.StatusForbidden, schema.ErrorCodeHumanRequired}),
		recoveryCodeWriteRefusal(answer{http.StatusForbidden, schema.ErrorCodeHumanRequired}),
		recoveryCodeRefusalRow(),
		invalidResetLinkRow(),
		// The admin door (issue #1330): an agent with no grant is refused at
		// the door, before any action, target or approval is looked at.
		{route: "GET /v1/admin/actions", what: "reads the admin catalog without a grant", want: answer{http.StatusForbidden, "forbidden"},
			probe: func(*world, subject) probe { return get("/v1/admin/actions") }},
		byID("GET /v1/principals", "reads A's upload storage directly", aMemberName, operatorOnly, func(_ *world, s subject) probe {
			return get("/v1/principals?name_prefix=" + url.QueryEscape(s.name))
		}),
		byID("POST /v1/admin/actions", "asks the admin door for A's upload storage without a grant", aMemberName, operatorOnly, func(_ *world, s subject) probe {
			return post("/v1/admin/actions", listUploadStorage(s.name))
		}),
		// Voice-only removal (issue #850) is a channel-manager route: an agent
		// is refused the class before any channel or target is looked at.
		{route: "DELETE /v1/channels/{channel}/voice/participants/{principal_id}", what: "removes an A member from voice in A's channel", pick: aChannel, want: answer{http.StatusForbidden, "forbidden"},
			probe: func(w *world, s subject) probe {
				return del("/v1/channels/" + s.name + "/voice/participants/" + id(w.a.people[0].id))
			}},
		// So is the moderator's mute (issue #3607): agents mute nobody.
		{route: "PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute", what: "mutes an A member for everyone in A's channel", pick: aChannel, want: answer{http.StatusForbidden, "forbidden"},
			probe: func(w *world, s subject) probe {
				return put("/v1/channels/"+s.name+"/voice/participants/"+id(w.a.people[0].id)+"/mute", nil)
			}},
		{route: "DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute", what: "lifts an A member's mute in A's channel", pick: aChannel, want: answer{http.StatusForbidden, "forbidden"},
			probe: func(w *world, s subject) probe {
				return del("/v1/channels/" + s.name + "/voice/participants/" + id(w.a.people[0].id) + "/mute")
			}},
		{route: "GET /v1/channels/{channel}/voice/mutes", what: "lists the mutes of A's channel", pick: aChannel, want: answer{http.StatusForbidden, "forbidden"},
			probe: func(_ *world, s subject) probe { return get("/v1/channels/" + s.name + "/voice/mutes") }},
		// Channel entry bans (issue #851) are the same class: an agent is
		// refused before any channel or target is looked at.
		{route: "GET /v1/channels/{channel}/bans", what: "lists the bans of A's channel", pick: aChannel, want: answer{http.StatusForbidden, "forbidden"},
			probe: func(_ *world, s subject) probe { return get("/v1/channels/" + s.name + "/bans") }},
		{route: "PUT /v1/channels/{channel}/bans/{principal_id}", what: "bans an A member from A's channel", pick: aChannel, want: answer{http.StatusForbidden, "forbidden"},
			probe: func(w *world, s subject) probe { return put("/v1/channels/"+s.name+"/bans/"+id(w.a.people[0].id), nil) }},
		{route: "DELETE /v1/channels/{channel}/bans/{principal_id}", what: "lifts a ban on an A member in A's channel", pick: aChannel, want: answer{http.StatusForbidden, "forbidden"},
			probe: func(w *world, s subject) probe {
				return del("/v1/channels/" + s.name + "/bans/" + id(w.a.people[0].id))
			}},
		byID("POST /v1/admin/actions", "asks the admin door to disable A's member", aMember, answer{http.StatusForbidden, "forbidden"}, func(_ *world, s subject) probe {
			return post("/v1/admin/actions", disableThrough(s.id))
		}),
		byID("POST /v1/admin/actions/{approval_id}/run", "runs A's approval through the admin door", aApproval, answer{http.StatusForbidden, "forbidden"}, func(_ *world, s subject) probe {
			return post("/v1/admin/actions/"+id(s.id)+"/run", nil)
		}),
		// The community's member list: an agent without directory.read is
		// refused (issue #3152; memberGrantPhase is one that holds it).
		{route: "GET /v1/directory/members", what: "asks for the community's members", want: answer{http.StatusForbidden, "forbidden"},
			probe: func(*world, subject) probe { return get("/v1/directory/members") }},
		// Channels are made by community members (issue #981): an agent
		// without channels.create_owned is refused before any name is
		// looked at (issue #3152).
		byID("POST /v1/channels", "makes a channel with A's private channel's name", aChannel, answer{http.StatusForbidden, "forbidden"}, func(_ *world, s subject) probe {
			return post("/v1/channels", schema.CreateChannelRequestV1{Name: s.name, Visibility: schema.ChannelPrivate})
		}),
		// The channel directory, self-join and leave are a community
		// member's (issue #982): an agent without channels.join_public is
		// refused before any lookup (issue #3152), the same for A's private
		// channel as for one never made.
		{route: "GET /v1/directory/channels", what: "lists the channel directory", want: answer{http.StatusForbidden, "forbidden"},
			probe: func(*world, subject) probe { return get("/v1/directory/channels") }},
		byID("POST /v1/channels/{channel}/join", "joins A's private channel", aChannel, answer{http.StatusForbidden, "forbidden"}, func(_ *world, s subject) probe {
			return post(ch(s)+"/join", nil)
		}),
		byID("POST /v1/channels/{channel}/leave", "leaves A's private channel", aChannel, answer{http.StatusForbidden, "forbidden"}, func(_ *world, s subject) probe {
			return post(ch(s)+"/leave", nil)
		}),
		byChannel("GET /v2/channels/{channel}/messages", "reads A's channel", func(_ *world, s subject) probe { return get("/v2/channels/" + s.name + "/messages") }),
		byChannel("POST /v2/channels/{channel}/messages", "posts to A's channel", func(_ *world, s subject) probe {
			return post("/v2/channels/"+s.name+"/messages", schema.PostMessageRequestV2{Body: "hello"})
		}),
		byChannel("POST /v2/channels/{channel}/typing", "types in A's channel", func(_ *world, s subject) probe {
			return post("/v2/channels/"+s.name+"/typing", schema.TypingRequestV1{})
		}),
		byChannel("GET /v1/sessions", "reads A's channel's roster", func(_ *world, s subject) probe { return get("/v1/sessions?channel=" + url.QueryEscape(s.name)) }),
		byChannel("GET /v1/runs", "lists A's channel's runs", func(_ *world, s subject) probe { return get("/v1/runs?channel=" + url.QueryEscape(s.name)) }),
		byChannel("GET /v1/events/ws", "opens the events socket of A's channel", func(_ *world, s subject) probe { return sock("/v1/events/ws", s.name, nil, true) }),
		byChannel("POST /v1/sessions/{id}/runs", "starts a run on its own session in A's channel", func(w *world, s subject) probe {
			return post("/v1/sessions/"+id(w.b.agentSession)+"/runs", schema.CreateRunRequestV1{Channel: s.name, Task: "t"})
		}),
		{route: "GET /v1/events/ws", what: "opens its own channel's events socket keeping A's session alive", pick: aSession, want: sessionNotFound,
			probe: func(w *world, s subject) probe {
				return sock("/v1/events/ws", w.b.main(), url.Values{"session": {id(s.id)}}, true)
			}},
		byID("POST /v1/sessions/{id}/heartbeat", "keeps A's agent's session alive", aSession, sessionNotFound, func(_ *world, s subject) probe {
			return post("/v1/sessions/"+id(s.id)+"/heartbeat", nil)
		}),
		byID("DELETE /v1/sessions/{id}", "ends A's agent's session", aSession, sessionNotFound, func(_ *world, s subject) probe { return del("/v1/sessions/" + id(s.id)) }),
		byID("POST /v1/sessions/{id}/runs", "starts a run on A's agent's session", aSession, sessionNotFound, func(w *world, s subject) probe {
			return post("/v1/sessions/"+id(s.id)+"/runs", schema.CreateRunRequestV1{Channel: w.b.main(), Task: "t"})
		}),
		byID("POST /v1/runs/{id}/state", "sets the state of A's run", aRun, runNotFound, func(_ *world, s subject) probe {
			return post("/v1/runs/"+id(s.id)+"/state", schema.SetRunStateRequestV1{State: schema.RunStateCompleted})
		}),
		byID("POST /v1/runs/{id}/activity", "adds activity to A's run", aRun, runNotFound, func(_ *world, s subject) probe {
			return post("/v1/runs/"+id(s.id)+"/activity", schema.AppendActivityRequestV1{Kind: schema.ActivityKindRunStarted, Summary: "s"})
		}),
		// The joiners of a link answer an agent as they answer any caller who
		// is not its maker or an operator: as for an id that never existed.
		byID("GET /v2/invites/{id}/joiners", "lists who joined through A's member link", aMemberLink, answer{http.StatusNotFound, schema.ErrorCodeInviteNotFound}, func(_ *world, s subject) probe {
			return get("/v2/invites/" + id(s.id) + "/joiners")
		}),
		byID("GET /v2/invites/{id}/joiners", "lists who joined through A's open link", aOpenLink, answer{http.StatusNotFound, schema.ErrorCodeInviteNotFound}, func(_ *world, s subject) probe {
			return get("/v2/invites/" + id(s.id) + "/joiners")
		}),
		byID("GET /v1/runs/{id}", "reads A's run", aRun, runNotFound, func(_ *world, s subject) probe { return get("/v1/runs/" + id(s.id)) }),
		byID("GET /v1/runs/{id}/activity", "reads A's run's activity", aRun, runNotFound, func(_ *world, s subject) probe { return get("/v1/runs/" + id(s.id) + "/activity") }),
		byID("GET /v1/runs/{id}/interventions", "reads A's run's interventions", aRun, runNotFound, func(_ *world, s subject) probe {
			return get("/v1/runs/" + id(s.id) + "/interventions")
		}),
		byID("GET /v1/interventions/{id}", "reads A's intervention", aIntervention, interNotFound, func(_ *world, s subject) probe {
			return get("/v1/interventions/" + id(s.id))
		}),
		byID("GET /v1/sessions/{id}/interventions", "polls A's agent's session for interventions", aSession, sessionNotFound, func(_ *world, s subject) probe {
			return get("/v1/sessions/" + id(s.id) + "/interventions")
		}),
		byID("POST /v1/interventions/{id}/ack", "answers A's intervention", aIntervention, interNotFound, func(_ *world, s subject) probe {
			return post("/v1/interventions/"+id(s.id)+"/ack", schema.AckInterventionRequestV1{State: schema.InterventionStateAcknowledged})
		}),
		noVoice("GET /v1/voice/occupancy", "reads voice occupancy", get("/v1/voice/occupancy")),
		noVoice("GET /v1/voice/occupancy/ws", "opens the voice occupancy socket", occupancySock(false)),
		noVoice("GET /v1/voice/occupancy/ws", "opens the voice occupancy socket with a ticket", occupancySock(true)),
		// A room (issue #3249): while no agent is let into voice, an agent's join
		// is refused before the id is looked up (roomAgentRows has real rooms).
		byID("POST /v1/temporary-rooms/{id}/join", "joins A's channel as if it were a room", aChannel, answer{http.StatusForbidden, "forbidden"}, func(_ *world, s subject) probe {
			return post("/v1/temporary-rooms/"+id(s.id)+"/join", nil)
		}),
		// Voice preferences (issue #2630) are a voice route like the rest:
		// an agent hears nobody and has none, whatever the body names.
		noVoice("GET /v1/voice/preferences", "reads voice preferences", get("/v1/voice/preferences")),
		noVoice("PUT /v1/voice/preferences", "sets voice preferences",
			put("/v1/voice/preferences", schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{}})),
		// Authentication validates the bearer or redeems the ticket. The
		// provenance guard then refuses the agent with 403 forbidden before
		// checking credential provenance or upgrading the socket (issue #2098).
		{route: personStream, what: "opens a person stream as an agent", want: answer{http.StatusForbidden, "forbidden"},
			probe: func(*world, subject) probe { return personSock(false) }},
		{route: personStream, what: "opens a person stream as an agent with a ticket", want: answer{http.StatusForbidden, "forbidden"},
			probe: func(*world, subject) probe { return personSock(true) }},
	}
}

// checkAgentDMDenials checks the audited reason for refusals on the person
// stream and DM routes, including requests naming nonexistent targets.
func (w *world) checkAgentDMDenials(agent *member) error {
	events, err := w.auditRows("access_denied")
	if err != nil {
		return err
	}
	seen := map[string]bool{"GET " + personPath: false}
	for _, r := range dmPersonRESTRows() {
		seen[r.route] = false
	}
	actor := fmt.Sprintf("principal:%d", agent.id)
	for _, e := range events {
		if _, relevant := seen[e.Subject]; e.Actor != actor || !relevant {
			continue
		}
		// These probes stay below audit thinning. The complete detail is
		// generic, so even one row naming a counterparty fails the check.
		const want = "capability=n/a target=none reason=agents_use_mcp"
		if e.Detail != want {
			return fmt.Errorf("access_denied of %s for %s has detail %q, want %q", actor, e.Subject, e.Detail, want)
		}
		seen[e.Subject] = true
	}
	for route, found := range seen {
		if !found {
			return fmt.Errorf("no access_denied of %s for %s with reason=agents_use_mcp in the audit log", actor, route)
		}
	}
	return nil
}

// mcpProbe is one tool call of B's agent naming one of A's objects.
type mcpProbe struct {
	tool string
	pick func(w *world) subject
	args func(w *world, s subject) map[string]any
}

// mcpProbes are the agent tools that take a channel or an id: each is asked
// about A's object and about one that never existed. The approval tools are
// asked only what reads (check_decision, await_decision); nothing of the
// approval path is changed or exercised beyond a read.
func mcpProbes() []mcpProbe {
	return []mcpProbe{
		{"read_channel", aChannel, func(_ *world, s subject) map[string]any { return map[string]any{"channel": s.name} }},
		{"post_message", aChannel, func(_ *world, s subject) map[string]any { return map[string]any{"channel": s.name, "body": "hello"} }},
		{"post_message", aChannel, func(_ *world, s subject) map[string]any {
			return map[string]any{"channel": s.name, "body": "hello", "thread_root_id": 1}
		}},
		{"check_decision", aApproval, func(_ *world, s subject) map[string]any { return map[string]any{"approval_id": s.id} }},
		{"await_decision", aApproval, func(_ *world, s subject) map[string]any { return map[string]any{"approval_id": s.id, "timeout_ms": 1} }},
		{"heartbeat", aSession, func(_ *world, s subject) map[string]any { return map[string]any{"session_id": s.id} }},
		{"end_session", aSession, func(_ *world, s subject) map[string]any { return map[string]any{"session_id": s.id} }},
		{"start_run", aSession, func(w *world, s subject) map[string]any {
			return map[string]any{"session_id": s.id, "channel": w.b.main(), "task": "t"}
		}},
		{"start_run", aChannel, func(w *world, s subject) map[string]any {
			return map[string]any{"session_id": w.b.agentSession, "channel": s.name, "task": "t"}
		}},
		{"update_run", aRun, func(_ *world, s subject) map[string]any {
			return map[string]any{"run_id": s.id, "state": string(schema.RunStateCompleted)}
		}},
		{"post_activity", aRun, func(_ *world, s subject) map[string]any {
			return map[string]any{"run_id": s.id, "kind": string(schema.ActivityKindRunStarted), "summary": "s"}
		}},
		{"poll_interventions", aSession, func(_ *world, s subject) map[string]any { return map[string]any{"session_id": s.id} }},
		{"ack_intervention", aIntervention, func(_ *world, s subject) map[string]any {
			return map[string]any{"intervention_id": s.id, "state": string(schema.InterventionStateAcknowledged)}
		}},
	}
}

// toolAnswer is what one tool call came back with: a refusal's code and
// message, or a result.
type toolAnswer struct {
	refused       bool
	code, message string
	text          string // everything the call returned, for the scan
}

func callTool(ctx context.Context, c *mcpclient.Client, tool string, args map[string]any) (toolAnswer, error) {
	raw, err := c.CallTool(ctx, tool, args)
	var te *mcpclient.ToolError
	switch {
	case errors.As(err, &te):
		return toolAnswer{refused: true, code: te.Code, message: te.Message, text: te.Error()}, nil
	case err != nil:
		return toolAnswer{}, err
	}
	return toolAnswer{text: string(raw)}, nil
}

// runMCP calls every probe as B's agent: each must be refused, the refusal
// must be the same for A's object as for a ghost, and nothing returned may
// hold a marker of A. It returns the calls made and, per tool, the codes
// they were refused with.
func (w *world) runMCP() (int, []string, error) {
	ctx, cancel := context.WithTimeout(stopCtx, 2*time.Minute)
	defer cancel()
	c := mcpclient.New(w.d.baseURL, w.b.agent.token)
	w.h.called(http.MethodPost, "/mcp")
	if err := c.Initialize(ctx, "isolation-check"); err != nil {
		return 0, nil, fmt.Errorf("MCP initialize as B's agent: %w", err)
	}
	var failures, codes []string
	n := 0
	for _, p := range mcpProbes() {
		s := p.pick(w)
		a := asked{ids: []kindID{{s.kind, s.id}}}
		if s.name != "" {
			a.strs = []string{s.name}
		}
		got, err := callTool(ctx, c, p.tool, p.args(w, s))
		n++
		if err != nil {
			failures = append(failures, fmt.Sprintf("  %s about A's %s: %v", p.tool, s.kind, err))
			continue
		}
		if leaks := w.marks.leaks([]byte(got.text), a); len(leaks) > 0 {
			failures = append(failures, fmt.Sprintf("  %s about A's %s: the answer holds %s", p.tool, s.kind, strings.Join(leaks, "; ")))
			continue
		}
		if !got.refused || got.code == "" {
			failures = append(failures, fmt.Sprintf("  %s about A's %s: answered %s, want a refusal with a code", p.tool, s.kind, w.h.redact(got.text)))
			continue
		}
		if extra := numbersBeyond(got.message, a); len(extra) > 0 {
			failures = append(failures, fmt.Sprintf("  %s about A's %s: the refusal %q holds numbers %v", p.tool, s.kind, got.message, extra))
			continue
		}
		codes = append(codes, p.tool+" "+got.code)
		g := w.ghost()
		g.kind = s.kind
		ghost, err := callTool(ctx, c, p.tool, p.args(w, g))
		n++
		if err != nil {
			failures = append(failures, fmt.Sprintf("  %s about a ghost: %v", p.tool, err))
			continue
		}
		if !ghost.refused || ghost.code != got.code || string(normalize([]byte(ghost.message), g)) != string(normalize([]byte(got.message), s)) {
			failures = append(failures, fmt.Sprintf("  %s: about A's %s %q %q, about one that never existed %q %q: the difference tells B that A's exists",
				p.tool, s.kind, got.code, got.message, ghost.code, ghost.message))
		}
	}
	if len(failures) > 0 {
		return n, codes, fmt.Errorf("%d of the MCP probes failed:\n%s", len(failures), strings.Join(failures, "\n"))
	}
	return n, codes, nil
}

// agentSession opens B's agent's own session in B's first channel.
func (w *world) openAgentSession() error {
	var sess schema.SessionV1
	if err := w.b.agent.api.call(http.MethodPost, "/v1/sessions", schema.CreateSessionRequestV1{Client: w.bName("agent"),
		Interventions: []schema.InterventionKind{schema.InterventionKindMessage}}, &sess); err != nil {
		return err
	}
	w.b.agentSession = sess.ID
	return nil
}

// ceilingPhase is the agent grant ceiling's rows (issue #3150): an agent of
// B's sponsored by an operator, granted read and post in two channels the
// operator made (ordinary memberships, as its creator), is refused in the one the operator was then removed from
// (sponsor_ceiling) and keeps the other; the owner sees the suspended grants
// and the agent is not shown them.
// ceilingChannelVisibility is the visibility of the sponsor's two channels,
// made while it is a member of B: public, since the Community preset turns
// members' private channels off (create_private_channels).
const ceilingChannelVisibility = schema.ChannelPublic

func (w *world) ceilingPhase() (err error) {
	// The sponsor's memberships must be ordinary (B5c): a channel made with
	// a credential someone else issued, as newPerson's is (the operator's),
	// seats its creator by operator standing, and a sponsor in by standing
	// delegates nothing there. So the sponsor joins through an invite, with
	// a credential of its own, and makes both channels itself while still a
	// member; then the owner promotes it, which ends that sign-in, and does
	// the rest: makes the agent, seats it, moves it to the sponsor and
	// writes its grant, which the ceiling holds against the sponsor's
	// memberships, not the writer's.
	inv, err := w.invite(w.op, schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{w.b.main()}})
	if err != nil {
		return fmt.Errorf("the sponsor's invite: %w", err)
	}
	sponsor, err := w.redeem(inv.Code, w.bName("ceiling-sponsor"))
	if err != nil {
		return fmt.Errorf("the sponsor joins: %w", err)
	}
	mk := func(name string) (schema.ChannelV0, error) {
		var resp schema.CreateChannelResponse
		err := sponsor.api.call(http.MethodPost, "/v1/channels", schema.CreateChannelRequestV1{Name: name, Visibility: ceilingChannelVisibility}, &resp)
		return resp.Channel, err
	}
	kept, err := mk(w.bName("ceiling-kept"))
	if err != nil {
		return fmt.Errorf("the sponsor's first channel: %w", err)
	}
	lost, err := mk(w.bName("ceiling-lost"))
	if err != nil {
		return fmt.Errorf("the sponsor's second channel: %w", err)
	}
	if err := w.op.call(http.MethodPut, "/v1/principals/"+itoa(sponsor.id)+"/role", schema.RoleChangeRequestV1{Role: schema.RoleOperator}, nil); err != nil {
		return fmt.Errorf("promoting the sponsor: %w", err)
	}
	var created schema.CreatePrincipalResponse
	if err := w.op.call(http.MethodPost, "/v0/principals", schema.CreatePrincipalRequest{Kind: schema.PrincipalAgent, Name: w.bName("ceiling-agent")}, &created); err != nil {
		return fmt.Errorf("making the agent: %w", err)
	}
	rwGrant := []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}
	for _, ch := range []schema.ChannelV0{kept, lost} {
		if err := w.op.call(http.MethodPut, fmt.Sprintf("/v1/channels/%s/members/%d", ch.Name, created.Principal.ID), nil, nil); err != nil {
			return fmt.Errorf("seating the agent in %s: %w", ch.Name, err)
		}
	}
	if err := w.op.call(http.MethodPut, fmt.Sprintf("/v1/principals/%d/sponsor", created.Principal.ID), schema.PutAgentSponsorRequestV1{SponsorID: sponsor.id}, nil); err != nil {
		return fmt.Errorf("moving the agent to the sponsor: %w", err)
	}
	// After the move, which ends every credential made before it (issue #3416).
	var cred schema.CreateCredentialResponseV1
	if err := w.op.call(http.MethodPost, fmt.Sprintf("/v1/principals/%d/credentials", created.Principal.ID), schema.CreateCredentialRequestV1{Label: "ceiling"}, &cred); err != nil {
		return fmt.Errorf("the agent's credential: %w", err)
	}
	w.h.secret("the ceiling agent's credential", cred.Token)
	req := schema.PutAgentManifestRequestV1{DisplayName: created.Principal.Name, Tier: schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost},
		Channels:     []schema.ChannelGrant{{ChannelID: kept.ID, Permissions: rwGrant}, {ChannelID: lost.ID, Permissions: rwGrant}}}
	if err := w.op.call(http.MethodPut, fmt.Sprintf("/v1/principals/%d/manifest", created.Principal.ID), req, nil); err != nil {
		return fmt.Errorf("the grant, within the sponsor's ceiling: %w", err)
	}
	if err := w.op.call(http.MethodDelete, fmt.Sprintf("/v1/channels/%s/members/%d", lost.Name, sponsor.id), nil, nil); err != nil {
		return fmt.Errorf("removing the sponsor: %w", err)
	}

	ctx, cancel := context.WithTimeout(stopCtx, time.Minute)
	defer cancel()
	c := mcpclient.New(w.d.baseURL, cred.Token)
	w.h.called(http.MethodPost, "/mcp")
	if err := c.Initialize(ctx, "isolation-check"); err != nil {
		return fmt.Errorf("MCP initialize as the ceiling agent: %w", err)
	}
	for _, p := range []struct {
		tool    string
		channel string
		refused bool
	}{
		{"post_message", lost.Name, true},
		{"read_channel", lost.Name, true},
		{"post_message", kept.Name, false},
		{"read_channel", kept.Name, false},
	} {
		args := map[string]any{"channel": p.channel}
		if p.tool == "post_message" {
			args["body"] = "ceiling"
		}
		got, err := callTool(ctx, c, p.tool, args)
		if err != nil {
			return fmt.Errorf("%s in %s: %w", p.tool, p.channel, err)
		}
		if got.refused != p.refused {
			return fmt.Errorf("%s in %s: refused=%v (%s), want %v", p.tool, p.channel, got.refused, w.h.redact(got.text), p.refused)
		}
	}
	var asOwner, asAgent schema.GetAgentManifestResponseV1
	if err := w.op.call(http.MethodGet, fmt.Sprintf("/v1/principals/%d/manifest", created.Principal.ID), nil, &asOwner); err != nil {
		return err
	}
	if len(asOwner.Suspended) != 2 || asOwner.Suspended[0].ChannelID != lost.ID || asOwner.Suspended[0].Reason != schema.SuspendedGrantSponsorNotMember {
		return fmt.Errorf("the owner's suspended list = %+v, want the two grants in %s", asOwner.Suspended, lost.Name)
	}
	agent := &member{name: created.Principal.Name, id: created.Principal.ID, token: cred.Token, credID: cred.Credential.ID}
	agent.api = w.as(agent)
	if status, raw, err := agent.api.do(http.MethodGet, fmt.Sprintf("/v1/principals/%d/manifest", created.Principal.ID), nil); err != nil {
		return err
	} else if status == http.StatusOK {
		if err := json.Unmarshal(raw, &asAgent); err != nil {
			return err
		}
		if asAgent.Suspended != nil {
			return fmt.Errorf("the agent is shown its suspended grants: %+v", asAgent.Suspended)
		}
	}
	w.h.say("ok   grant ceiling: B's agent, sponsored by an operator then removed from one of its channels, was refused there (read and post) and kept the other; the owner sees the two suspended grants and the agent is not shown them")
	return nil
}

// agentVoicePhase is the voice grants' rows (issue #3242): an agent of B's
// that B's owner gave voice.join, voice_listen and voice_talk in B's first
// channel, with a credential the owner made. A's private channel answers it on
// every voice route as one never made. In its own channel, and on the routes
// without one, it is refused as every agent is, audited agents_no_voice: no
// server lets an agent into voice before issue #3245 lands
// (agentVoiceReady in internal/server/agent_voice.go). The change that
// removes that constant turns the second half into what the agent is given,
// and what it is not told of A's voice.
func (w *world) agentVoicePhase() error {
	agent, err := w.newAgent(w.bName("voice-agent"), w.b)
	if err != nil {
		return err
	}
	manifest := fmt.Sprintf("/v1/principals/%d/manifest", agent.id)
	req := schema.PutAgentManifestRequestV1{DisplayName: agent.name, Tier: schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityVoiceJoin},
		Channels: []schema.ChannelGrant{{ChannelID: w.b.chanIDs[0], Permissions: []schema.ChannelPermission{
			schema.ChannelPermissionRead, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk}}}}
	if err := w.op.call(http.MethodPut, manifest, req, nil); err != nil {
		return fmt.Errorf("the owner's voice grant: %w", err)
	}
	var stored schema.GetAgentManifestResponseV1
	if err := w.op.call(http.MethodGet, manifest, nil, &stored); err != nil {
		return err
	}
	if !stored.Manifest.Allows(schema.CapabilityVoiceJoin) || !stored.Manifest.AllowsChannel(w.b.chanIDs[0], schema.ChannelPermissionVoiceTalk) {
		return fmt.Errorf("the voice grant was not stored, so its refusal would prove nothing")
	}
	answerOf := func(method, path string, body any) (answer, string, error) {
		status, raw, err := agent.api.do(method, path, body)
		if err != nil {
			return answer{}, "", fmt.Errorf("%s %s: %w", method, w.h.redact(path), err)
		}
		var e schema.Error
		_ = json.Unmarshal(raw, &e)
		return answer{status, e.Code}, string(raw), nil
	}
	onChannel := []struct {
		method, suffix string
		body           any
	}{
		{http.MethodPost, "/voice/session", nil},
		{http.MethodGet, "/voice/session?join=fixture-join-0001", nil},
		{http.MethodGet, "/voice", nil},
		{http.MethodPost, "/voice/share", nil},
		{http.MethodDelete, "/voice/share", nil},
		{http.MethodPost, "/voice/camera", nil},
		{http.MethodDelete, "/voice/camera", nil},
		{http.MethodPost, "/voice/companion", schema.VoiceCompanionRequestV1{Publish: schema.VoiceCompanionPublishScreen, Subscribe: true}},
		{http.MethodDelete, "/voice/companion", nil},
		{http.MethodPut, "/voice/companion/audio", schema.VoiceCompanionAudioRequestV1{Scope: schema.VoiceShareAudioScopeSystemExcludingCall}},
		{http.MethodDelete, "/voice/companion/audio", nil},
		{http.MethodPost, "/voice/transmit", schema.VoiceTransmitReportV1{State: schema.VoiceTransmitStateStarted}},
		{http.MethodPut, "/voice/presence-state", schema.VoicePresenceStateV1{ParticipantSID: "PA_x", Revision: 1}},
	}
	refused := answer{http.StatusForbidden, "forbidden"}
	for _, r := range onChannel {
		what := r.method + " /v1/channels/{channel}" + r.suffix
		aAnswer, aBody, err := answerOf(r.method, "/v1/channels/"+url.PathEscape(w.a.main())+r.suffix, r.body)
		if err != nil {
			return err
		}
		never, neverBody, err := answerOf(r.method, "/v1/channels/"+url.PathEscape(w.bName("never-made"))+r.suffix, r.body)
		if err != nil {
			return err
		}
		if aAnswer != channelNotFound || aAnswer != never || aBody != neverBody {
			return fmt.Errorf("%s: A's channel answers %v %s, one never made %v %s", what, aAnswer, w.h.redact(aBody), never, w.h.redact(neverBody))
		}
		own, body, err := answerOf(r.method, "/v1/channels/"+url.PathEscape(w.b.main())+r.suffix, r.body)
		if err != nil {
			return err
		}
		if own != refused {
			return fmt.Errorf("%s in its own channel = %v %s, want %v", what, own, w.h.redact(body), refused)
		}
		// The audit log names the route, without the query.
		route, _, _ := strings.Cut(what, "?")
		if err := w.agentVoiceDenied(agent, route); err != nil {
			return err
		}
	}
	for _, path := range []string{"/v1/voice/occupancy", "/v1/voice/occupancy/ws", "/v1/voice/preferences", "/v1/voice/ws?channel=" + url.QueryEscape(w.b.main())} {
		got, body, err := answerOf(http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		if got != refused {
			return fmt.Errorf("GET %s = %v %s, want %v", w.h.redact(path), got, w.h.redact(body), refused)
		}
	}
	w.h.say("ok   agent voice: B's agent, given voice.join, voice_listen and voice_talk by the owner, was answered for A's private channel exactly as for one never made on %d voice routes, and was refused voice in its own channel, audited agents_no_voice, as every agent is until #3245", len(onChannel))
	return nil
}

// withoutMemberLike is caps without the member-like capabilities of issue
// #3152, for the agents whose rows prove a route refuses an agent without
// them.
func withoutMemberLike(caps []schema.Capability) []schema.Capability {
	return slices.DeleteFunc(slices.Clone(caps), func(c schema.Capability) bool {
		return c == schema.CapabilityChannelsCreateOwned || c == schema.CapabilityChannelsJoinPublic || c == schema.CapabilityDirectoryRead
	})
}

// memberGrantPhase is the member-like agent grants' rows (issue #3152): an
// agent of B's, sponsored by an operator of B's and holding
// channels.create_owned, channels.join_public and directory.read, makes a
// channel of its own and posts there, but reaches nothing of A's that a
// member of B's could not: A's private channel is the 404 of one never made
// to join and absent from its channel directory, an A person and another
// sponsor's agent are the one 404 to add to its channel, and the member
// directory lists A's hidden principal to it no more than to anyone, and no
// operator field of anyone's.
func (w *world) memberGrantPhase() error {
	sponsor, err := w.newPerson(w.bName("grant-sponsor"), w.b.main())
	if err != nil {
		return err
	}
	if err := w.op.call(http.MethodPut, "/v1/principals/"+itoa(sponsor.id)+"/role", schema.RoleChangeRequestV1{Role: schema.RoleOperator}, nil); err != nil {
		return fmt.Errorf("promoting the sponsor: %w", err)
	}
	var created schema.CreatePrincipalResponse
	if err := sponsor.api.call(http.MethodPost, "/v0/principals", schema.CreatePrincipalRequest{Kind: schema.PrincipalAgent, Name: w.bName("grant-agent")}, &created); err != nil {
		return fmt.Errorf("the sponsor makes its agent: %w", err)
	}
	var cred schema.CreateCredentialResponseV1
	if err := sponsor.api.call(http.MethodPost, fmt.Sprintf("/v1/principals/%d/credentials", created.Principal.ID), schema.CreateCredentialRequestV1{Label: "grants"}, &cred); err != nil {
		return fmt.Errorf("the agent's credential: %w", err)
	}
	w.h.secret("the member-grant agent's credential", cred.Token)
	req := schema.PutAgentManifestRequestV1{DisplayName: created.Principal.Name, Tier: schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost,
			schema.CapabilityChannelsCreateOwned, schema.CapabilityChannelsJoinPublic, schema.CapabilityDirectoryRead}}
	// The owner writes the grant: since issue #3151 a sponsor's widening
	// waits for an agent-scope approval, and this server names no channel
	// for one. The sponsor stays the agent's sponsor, so the ceiling is its.
	if err := w.op.call(http.MethodPut, fmt.Sprintf("/v1/principals/%d/manifest", created.Principal.ID), req, nil); err != nil {
		return fmt.Errorf("the owner's grant: %w", err)
	}
	agent := &member{name: created.Principal.Name, id: created.Principal.ID, token: cred.Token, credID: cred.Credential.ID}
	agent.api = w.as(agent)

	// Its own channel: made, posted in, and not managed. Public: the
	// matrix's permissions leave members' create_private_channels cell off,
	// and an agent creates only what a member may (issue #3152).
	room := w.bName("agent-room")
	var made schema.CreateChannelResponseV1
	if err := agent.api.call(http.MethodPost, "/v1/channels", schema.CreateChannelRequestV1{Name: room, Visibility: schema.ChannelPublic}, &made); err != nil {
		return fmt.Errorf("the agent makes its channel: %w", err)
	}
	if made.Channel.Manages {
		return fmt.Errorf("the agent manages the channel it made")
	}
	if err := agent.api.call(http.MethodPost, "/v2/channels/"+url.PathEscape(room)+"/messages", schema.PostMessageRequestV2{Body: "made here"}, nil); err != nil {
		return fmt.Errorf("the agent posts in its channel: %w", err)
	}

	// A's private channel answers as one never made.
	want := func(what string, status int, code string, method, path string) (string, error) {
		got, raw, err := agent.api.do(method, path, nil)
		if err != nil {
			return "", fmt.Errorf("%s: %w", what, err)
		}
		var e schema.Error
		_ = json.Unmarshal(raw, &e)
		if got != status || e.Code != code {
			return "", fmt.Errorf("%s = %d %s, want %d %s", what, got, w.h.redact(string(raw)), status, code)
		}
		return string(raw), nil
	}
	aPrivate, err := want("joining A's private channel", http.StatusNotFound, "channel_not_found", http.MethodPost, "/v1/channels/"+url.PathEscape(w.a.main())+"/join")
	if err != nil {
		return err
	}
	never, err := want("joining a channel never made", http.StatusNotFound, "channel_not_found", http.MethodPost, "/v1/channels/"+url.PathEscape(w.bName("never-made"))+"/join")
	if err != nil {
		return err
	}
	if aPrivate != never {
		return fmt.Errorf("joining: A's private channel answers %s, a channel never made %s", w.h.redact(aPrivate), never)
	}
	var listing schema.ChannelDirectoryResponseV1
	if err := agent.api.call(http.MethodGet, "/v1/directory/channels", nil, &listing); err != nil {
		return err
	}
	for _, c := range listing.Channels {
		if slices.Contains(w.a.channels, c.Name) {
			return fmt.Errorf("the agent's channel directory lists A's private channel %s", w.h.redact(c.Name))
		}
	}
	if _, err := want("listing every channel", http.StatusForbidden, "forbidden", http.MethodGet, "/v1/directory/channels?scope=all"); err != nil {
		return err
	}

	// Its channel takes only its sponsor's agents.
	for _, target := range []struct {
		what string
		id   int64
	}{{"an A person", w.a.people[0].id}, {"B's agent, another sponsor's", w.b.agent.id}, {"A's hidden principal", w.a.hidden.id}} {
		if _, err := want("adding "+target.what+" to its channel", http.StatusNotFound, "principal_not_found", http.MethodPut,
			fmt.Sprintf("/v1/channels/%s/members/%d", url.PathEscape(room), target.id)); err != nil {
			return err
		}
	}

	// The member directory is its sponsor's view, without operator fields.
	var page schema.ServerMembersResponseV1
	if err := agent.api.call(http.MethodGet, "/v1/directory/members?limit=200", nil, &page); err != nil {
		return err
	}
	for _, m := range page.Members {
		if m.ID == w.a.hidden.id {
			return fmt.Errorf("the agent's member directory lists A's hidden principal")
		}
		if m.Owner || m.VoiceAllowed != nil || m.MayInvite != nil || m.InvitedBy != nil {
			return fmt.Errorf("the agent's member directory shows operator fields of principal %d", m.ID)
		}
	}
	w.h.say("ok   member-like grants: B's agent holding channels.create_owned, channels.join_public and directory.read made and posted in a channel it does not manage, was answered for A's private channel exactly as for one never made, did not see it listed, could add no A person, hidden principal or other sponsor's agent, and read the member directory without A's hidden principal or any operator field")
	return nil
}
