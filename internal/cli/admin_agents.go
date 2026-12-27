package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

// Agents and their sponsors (Permissions V2 B5d, issue #3148). Every agent
// has one sponsor, the person accountable for it; only an owner moves an
// agent to another. Both commands are clients of the public API (ADR-001):
// the listing reads GET /v1/principals, and the move is
// PUT /v1/principals/{id}/sponsor.
//
// Agent scope re-approval (B5g, issue #3151): a widening by anyone but an
// owner is held for approval. `agents requests` lists the requests (GET
// /v1/agents/scope-requests), `agents apply` applies an approved one once
// (POST /v1/agents/scope-requests/{id}/apply), and `agents settings` and
// `agents scope-channel` read and name the channel that decides them
// (GET and PUT /v1/agents/settings).

// allPrincipals reads every page of the principal list, what the listing
// and the name lookups below need.
func allPrincipals(ctx context.Context, r *adminRun, what string) ([]schema.PrincipalAdminV1, error) {
	filter := PrincipalListFilter{Limit: schema.MaxListPrincipalsLimit}
	all := []schema.PrincipalAdminV1{}
	for n := 0; ; n++ {
		if n == maxListPages {
			return nil, fmt.Errorf("cli: admin agents %s: the server's pages do not end", what)
		}
		page, err := r.client.ListPrincipals(ctx, filter)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Principals...)
		if page.NextBefore == 0 {
			return all, nil
		}
		// Pages go down by id; one that does not would never end.
		if filter.Before != 0 && page.NextBefore >= filter.Before {
			return nil, fmt.Errorf("cli: admin agents %s: the server's pages do not move forward", what)
		}
		filter.Before = page.NextBefore
	}
}

// adminAgentsList prints each agent with its sponsor's name: "<id> <state>
// sponsor <sponsor name> <agent name>", "-" for an agent with none. With
// --json it prints the agents' admin records, sponsor_id included.
func adminAgentsList(ctx context.Context, r *adminRun) error {
	all, err := allPrincipals(ctx, r, "list")
	if err != nil {
		return err
	}
	names := make(map[int64]string, len(all))
	agents := []schema.PrincipalAdminV1{}
	for _, p := range all {
		names[p.ID] = p.Name
		if p.Kind == schema.PrincipalAgent {
			agents = append(agents, p)
		}
	}
	if r.opts.asJSON {
		return r.printJSON(schema.ListPrincipalsResponseV1{Principals: agents})
	}
	for _, a := range agents {
		sponsor := "-"
		if a.SponsorID != nil {
			sponsor = names[*a.SponsorID]
			if sponsor == "" {
				sponsor = strconv.FormatInt(*a.SponsorID, 10)
			}
		}
		if _, err := fmt.Fprintf(r.stdout, "%d %s sponsor %s %s\n", a.ID, principalState(a), safeLine(sponsor), safeLine(a.Name)); err != nil {
			return err
		}
	}
	return nil
}

// adminAgentsSponsor moves an agent to another sponsor. Each argument is a
// principal id or an exact name. The server decides who may (an owner, with
// recent authentication) and whether the person may sponsor. A move from one
// sponsor to another ends the agent's credentials and hooks (issue #3416), so
// the line says what to do next. The answer has no field for that: whether
// this was a move is read from the sponsor the agent was listed with. Whether
// the server ended them is read from live_credentials, 0 when it did.
func adminAgentsSponsor(ctx context.Context, r *adminRun) error {
	all, err := allPrincipals(ctx, r, "sponsor")
	if err != nil {
		return err
	}
	agentID, err := principalNamed(all, r.pos[0], schema.PrincipalAgent)
	if err != nil {
		return fmt.Errorf("cli: admin agents sponsor: %w", err)
	}
	sponsorID, err := principalNamed(all, r.pos[1], schema.PrincipalHuman)
	if err != nil {
		return fmt.Errorf("cli: admin agents sponsor: %w", err)
	}
	resp, err := r.client.PutAgentSponsor(ctx, agentID, sponsorID)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(resp)
	}
	var before *int64
	for _, p := range all {
		if p.ID == agentID {
			before = p.SponsorID
		}
	}
	name, sponsor := safeLine(resp.Principal.Name), safeLine(r.pos[1])
	enable := ""
	if resp.Principal.DisabledAt != nil {
		enable = "; it is still disabled: enable it with conch admin principal enable " + strconv.FormatInt(agentID, 10)
	}
	switch {
	case before != nil && *before == sponsorID:
		return r.say("agent %d %s is already sponsored by %s; nothing changed%s\n", agentID, name, sponsor, enable)
	case before == nil:
		return r.say("agent %d %s is now sponsored by %s%s\n", agentID, name, sponsor, enable)
	}
	if err := r.say("agent %d %s is now sponsored by %s%s\n", agentID, name, sponsor, enable); err != nil {
		return err
	}
	if n := resp.Principal.LiveCredentials; n != 0 {
		// A server that predates issue #3416 ends nothing.
		return r.say("WARNING: this server did not end the agent's earlier access: %d of its old credentials still work, and so do its hooks. Revoke them: conch admin credential list %d, then conch admin credential revoke <credential-id>; conch admin hook list, then conch admin hook revoke <hook-id>\n", n, agentID)
	}
	return r.say("its earlier credentials and hooks no longer work: give it a new credential with conch admin credential issue %d --label <label>, and make its hooks again\n", agentID)
}

// principalNamed finds the principal of kind that arg names, by id or by
// exact name, among all.
func principalNamed(all []schema.PrincipalAdminV1, arg string, kind schema.PrincipalKind) (int64, error) {
	if id, err := strconv.ParseInt(arg, 10, 64); err == nil {
		if id <= 0 {
			return 0, errors.New("an id must be a positive integer")
		}
		for _, p := range all {
			if p.ID == id && p.Kind == kind {
				return id, nil
			}
		}
		return 0, fmt.Errorf("no %s has id %d", kind, id)
	}
	for _, p := range all {
		if p.Name == arg && p.Kind == kind {
			return p.ID, nil
		}
	}
	return 0, fmt.Errorf("no %s is named %q", kind, safeLine(arg))
}

// adminAgentsRequests prints each scope request: "<id> <state> agent <id>
// <name> by <writer> approval <id>", newest first. With --json it prints the
// list as the server answered it.
func adminAgentsRequests(ctx context.Context, r *adminRun) error {
	list, err := r.client.ListAgentScopeRequests(ctx)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(list)
	}
	if !list.RequestsOn {
		if err := r.say("agent scope requests are off: name a channel with conch admin agents scope-channel\n"); err != nil {
			return err
		}
	}
	for _, q := range list.Requests {
		state := string(q.State)
		if q.VoidReason != "" {
			state += " (" + string(q.VoidReason) + ")"
		}
		if _, err := fmt.Fprintf(r.stdout, "%d %s agent %d %s by %s approval %d\n", q.ID, state, q.AgentID,
			safeLine(q.AgentName), safeLine(q.RequestedByName), q.ApprovalID); err != nil {
			return err
		}
	}
	return nil
}

// adminAgentsApply applies an approved scope request, once. The server
// writes what the request stored, never anything the CLI sends.
func adminAgentsApply(ctx context.Context, r *adminRun) error {
	got, err := r.client.ApplyAgentScopeRequest(ctx, r.id)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(got)
	}
	return r.say("applied scope request %d: agent %d %s has its new manifest\n", got.ID, got.AgentID, safeLine(got.AgentName))
}

// adminAgentsSettings prints which channel decides agent scope requests.
func adminAgentsSettings(ctx context.Context, r *adminRun) error {
	st, err := r.client.AgentSettings(ctx)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(st)
	}
	if st.ScopeRequestChannelID == nil {
		return r.say("agent scope requests: off (no channel named)\n")
	}
	return r.say("agent scope requests: decided in channel %d\n", *st.ScopeRequestChannelID)
}

// adminAgentsScopeChannel names the agent-scope approval channel by id, or
// none ("none" or 0), which turns held widenings into refusals.
func adminAgentsScopeChannel(ctx context.Context, r *adminRun) error {
	var id int64
	if arg := r.pos[0]; arg != "none" {
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("cli: admin agents scope-channel: %q is not a channel id or none", safeLine(arg))
		}
		id = n
	}
	st, err := r.client.PutAgentSettings(ctx, id)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(st)
	}
	if st.ScopeRequestChannelID == nil {
		return r.say("agent scope requests are off: an operator's widening is now refused\n")
	}
	return r.say("agent scope requests are decided in channel %d\n", *st.ScopeRequestChannelID)
}
