package server

import (
	"fmt"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The declared route policy (Permissions V2 B5, issue #3145;
// docs/design/permissions-v2/03-design.md §3.5 and §5.0,
// 04-multi-community.md §3.2 and §5.3). Every entry of the route table
// states what it does with an agent caller and with a break-glass caller, so
// that a new route cannot forget either decision: TestRouteTable fails a route
// whose policy is unset, and pins each route's values.

// agentPolicyKind is a route's decision for an agent caller. The zero value
// is agentUndeclared, which New refuses to register (mustDeclarePolicy) and
// TestRouteTable fails; guarded would refuse every agent on it, so a route
// added without a decision is never open to agents.
type agentPolicyKind int

const (
	// agentUndeclared: no decision. A wiring bug; agents are refused.
	agentUndeclared agentPolicyKind = iota
	// agentAllowed: the table lets an agent through, and the route's class
	// check and handler admit it, as they always did. An allowed route
	// refuses no agent for being an agent; a route whose class, guard or
	// handler refuses every agent is agentRefusedElsewhere instead.
	agentAllowed
	// agentManifest: the table lets an agent through, and the agent's
	// manifest decides: a scoped grant in the handler (capability, channel
	// grant, membership), or its admin grant when the admin door dispatches
	// the route.
	agentManifest
	// agentRefused: the table refuses an agent before the class check and
	// the handler, with the route's refusal: its error code, message and
	// access_denied reason. The admin door's dispatch of the route is let
	// through, as it always was (ai-administrators §3.4).
	agentRefused
	// agentRefusedElsewhere: every agent is refused today, but not by the
	// table: by the route's class (an operator, owner or permission class
	// no agent holds), by guard's own-credential gate (requireDMCredential),
	// or by the handler, whose refusal has a shape of its own (an answer
	// after the caller check, a code such as human_required, a refusal that
	// also covers guests, an audit subject or channel of its own). The
	// table records where and why, and lets the request through to that
	// refusal unchanged: applyAgentPolicy treats it as agentAllowed. Moving
	// such a refusal into the table is a later, behaviour-checked change.
	agentRefusedElsewhere
)

// agentRefuser is where an agentRefusedElsewhere route refuses an agent.
type agentRefuser int

// The zero value names nowhere: TestRouteTable fails an
// agentRefusedElsewhere route that leaves it unset.
const (
	// refusedByClass: the route's access class, which no agent holds.
	refusedByClass agentRefuser = iota + 1
	// refusedByGuard: requireDMCredential, which guard wraps the
	// selfMadeCredentialRoutes in.
	refusedByGuard
	// refusedByHandler: the handler.
	refusedByHandler
)

// agentRefusal is how an agentRefused route answers an agent: 403 with code
// and message, audited as access_denied with reason.
type agentRefusal struct {
	code    string
	reason  string
	message string
}

// agentPolicy is a route's agent decision. refusal is set only when kind is
// agentRefused; by and reason only when it is agentRefusedElsewhere, reason
// then being the access_denied reason the refusal is audited with, or its
// error code when it is not audited.
type agentPolicy struct {
	kind    agentPolicyKind
	refusal agentRefusal
	by      agentRefuser
	reason  string
}

// agentsRefusedByHandler is the agentRefusedElsewhere policy of a route
// whose handler refuses every agent with reason.
func agentsRefusedByHandler(reason string) agentPolicy {
	return agentPolicy{kind: agentRefusedElsewhere, by: refusedByHandler, reason: reason}
}

// agentsRefused is the agentRefused policy answering 403 forbidden with
// message, audited with reason.
func agentsRefused(reason, message string) agentPolicy {
	return agentsRefusedWithCode(errForbidden.Code, reason, message)
}

// agentsRefusedWithCode is agentsRefused for a route whose refusal of an
// agent has an error code of its own in pkg/schema.
func agentsRefusedWithCode(code, reason, message string) agentPolicy {
	return agentPolicy{kind: agentRefused, refusal: agentRefusal{code: code, reason: reason, message: message}}
}

// The agent policies of the route table. The refused ones are the refusals
// the humansOnly wrappers used to make, word for word.
var (
	agentsAllowed  = agentPolicy{kind: agentAllowed}
	agentsManifest = agentPolicy{kind: agentManifest}
	// agentsRefusedByClass: an operator, owner or permission route the
	// admin door does not dispatch. The class refuses an agent with 403
	// forbidden, audited with that code.
	agentsRefusedByClass = agentPolicy{kind: agentRefusedElsewhere, by: refusedByClass, reason: errForbidden.Code}
	// agentsRefusedByDMGuard: a person's own DMs, calls and stream
	// (selfMadeCredentialRoutes): requireDMCredential refuses an agent with
	// 403 forbidden, audited agents_use_mcp (ADR-017 decision 14).
	agentsRefusedByDMGuard = agentPolicy{kind: agentRefusedElsewhere, by: refusedByGuard, reason: denyAgentOnHumanRoute}

	// refuseAgentsApprovals: agents request and observe approvals through
	// MCP, where the manifest and membership gates apply; letting an agent
	// credential use the REST approval routes would bypass them.
	refuseAgentsApprovals = agentsRefused(denyAgentOnHumanRoute, "agents use the MCP endpoint for approvals")
	// refuseAgentsChannelAdmin: the channel-manager routes administer a
	// channel, which an agent never does but through the door.
	refuseAgentsChannelAdmin = agentsRefused(denyAgentOnHumanRoute, "agents cannot administer channels")
	// refuseAgentsTemporaryRooms: an agent never owns a temporary room (03
	// §6.8, issue #3234).
	refuseAgentsTemporaryRooms = agentsRefused(denyAgentOnHumanRoute, "agents cannot make temporary rooms")
	// Channel creation (issue #981), the channel directory, self-join and
	// leave (issue #982) and the member directory (issue #983) refused every
	// agent until the member-like grants of issue #3152: those routes are
	// agentsManifest now, decided by channels.create_owned,
	// channels.join_public and directory.read.
	// refuseAgentsFiles: no capability lets an agent read a file, so the
	// refusal comes before the handler looks at the file, and it is the same
	// for an agent that may upload (issues #23, #1798).
	refuseAgentsFiles = agentsRefused(denyAgentFiles, agentFilesRefusal)
	// refuseAgentsAvatar: agents have no avatar (issue #2596).
	refuseAgentsAvatar = agentsRefusedWithCode(schema.ErrorCodeAgentsNoAvatar, schema.ErrorCodeAgentsNoAvatar,
		"agents have no avatar: they cannot set, remove or fetch one")
	// refuseAgentsBadges: an agent wears badges as a person does, and neither
	// gives nor takes off one yet (docs/design/profile-badges.md §4, §8). An
	// AI administrator's way in is a slice of its own.
	refuseAgentsBadges = agentsRefused(denyAgentOnHumanRoute, "agents cannot make, give or take off badges")
)

// agentsNoRoomJoin is the message of the 403 an agent gets from the join of a
// temporary room while agents are not let into voice, or without voice.join. The
// handler gives it (agentRoomJoinAdmitted): the route is agentsManifest, an
// agent joining by the lobby's grants (03 §6.4, issue #3249).
const agentsNoRoomJoin = "agents cannot join temporary rooms"

// breakGlassPolicy is a route's decision for a break-glass caller
// (04-multi-community.md §3.2). No break-glass principal class exists yet
// (multi-community P4 adds it), and nothing reads the decision at runtime:
// it is recorded now so that P4 changes data, not wrappers. The zero value
// is undeclared, which TestRouteTable fails.
type breakGlassPolicy int

const (
	breakGlassUndeclared breakGlassPolicy = iota
	// breakGlassRefused: a break-glass principal may not use the route. It
	// is every route's decision until P4 names the moderation routes it may.
	breakGlassRefused
	// breakGlassAllowed: a break-glass principal may use the route. No route
	// has it yet.
	breakGlassAllowed
)

// policy sets rt's agent and break-glass decisions. It is a method on the
// rt(...) value, as needs is, so routes.go still lists every route as
// rt("...", and each line carries both decisions.
func (rt route) policy(agent agentPolicy, breakGlass breakGlassPolicy) route {
	rt.agent = agent
	rt.breakGlass = breakGlass
	return rt
}

// mustDeclarePolicy panics on a route that leaves its agent or break-glass
// decision unset, or its temporary-room decision where it takes a channel
// (mustDeclareRoomPolicy). New calls it on every route it registers, the web routes
// included, as the mux panics on a pattern it cannot register: the table is
// code, so a missing decision is a programming error that no test run or
// start-up can miss.
func mustDeclarePolicy(rt route) {
	if rt.agent.kind == agentUndeclared || rt.breakGlass == breakGlassUndeclared {
		panic(fmt.Sprintf("server: route %q declares no agent or break-glass policy (route_agent_policy.go)", rt.pattern))
	}
	mustDeclareRoomPolicy(rt)
}

// applyAgentPolicy wraps guard(rt) with rt's agent decision. guarded puts it
// inside the preview step and outside the class check, so a refused agent is
// refused after it is authenticated and before its class is looked at. It is
// the one place a route's agent refusal is applied.
func (s *Server) applyAgentPolicy(rt route, next http.Handler) http.Handler {
	switch rt.agent.kind {
	case agentAllowed, agentManifest, agentRefusedElsewhere:
		return next
	case agentRefused:
		return s.refuseAgentCaller(rt.agent.refusal, next)
	default:
		// No decision is a wiring bug (TestRouteTable pins every route): it
		// fails closed for agents, the door's dispatch included.
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if caller, ok := callerFrom(r.Context()); ok && caller.Kind == store.PrincipalAgent {
				writeInternalError(w)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// refuseAgentCaller refuses an agent caller with refusal, audited as
// access_denied, before next runs. The admin door's dispatch of the route is
// let through (ai-administrators §3.4): the agent is then judged by the
// route's class and the handler like an operator, with its grant as
// authority. No network request carries the mark, and the mark admits only
// the route it names. With no caller (AuthOff) or a human caller next runs
// unchanged.
//
// It is called only by the route builder (applyAgentPolicy) and the preview
// step (previewStep); TestAgentRefusalOnlyFromTheTable pins that.
func (s *Server) refuseAgentCaller(refusal agentRefusal, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, dispatched := dispatchedHere(r); dispatched {
			next.ServeHTTP(w, r)
			return
		}
		if caller, ok := callerFrom(r.Context()); ok && caller.Kind == store.PrincipalAgent {
			subject := r.Pattern
			if subject == "" {
				subject = "<unmatched>"
			}
			s.auditAgentDenial(r.Context(), caller.ID, subject, "", 0, refusal.reason)
			writeError(w, http.StatusForbidden, refusal.code, refusal.message)
			return
		}
		next.ServeHTTP(w, r)
	})
}
