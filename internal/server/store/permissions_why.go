package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/njdaniel/conch/pkg/schema"
)

// Who can, and why (Permissions V2 B7a-2, issue #3251;
// docs/design/permissions-v2/03-design.md §7 item 5, decisions D-B7-1 and
// D-B7-2). ExplainPermission answers whether a principal may do one action
// now, with the chain of rules behind the answer.
//
// Nothing here decides anything a route acts on, and nothing re-states a
// rule. Each link is the answer of the function that decides that rule
// (roleHolds, brakeWithholds and principalHolds for the document;
// IsChannelMember, ManagesChannel and CanDecideApprovals for the channel;
// channelWriteTx for the posting rule; agentSponsorEligibleTx,
// agentManifestTx, permissionWithinCeilingTx and
// agentManifestWithinCeilingTx for an agent), and allowed is the answer of
// the deciding function itself (principalHolds after withAgentGrantTx, the
// manifest the gate uses). If the chain's links do not all hold exactly
// when allowed does, the answer is an error (errWhyDisagrees) rather than
// an inconsistent explanation. That check is internal only: it does not
// prove allowed equals what the action's route decides. That guarantee is
// TestPermissionWhyAgreesWithTheDecision, which asks the real routes.

// errWhyDisagrees is an explanation whose links do not agree with its own
// allowed: a bug in this file. It says nothing about the route's decision.
var errWhyDisagrees = errors.New("store: who-can-and-why: the chain disagrees with its own answer")

// IsWhyTarget reports whether principalID may be asked about by
// who-can-and-why: a member of the community (isMemberTx, the preview's
// test), or an agent that is neither disabled nor hidden. An unknown
// principal is not one.
func (s *Store) IsWhyTarget(ctx context.Context, principalID int64) (bool, error) {
	member, err := isMemberTx(ctx, s.db, principalID)
	if err != nil || member {
		return member, err
	}
	var agent bool
	err = s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM principals p WHERE p.id = ? AND p.kind = 'agent' AND p.disabled_at IS NULL AND p.hidden_at IS NULL)`,
		principalID).Scan(&agent)
	if err != nil {
		return false, fmt.Errorf("store: is why target: %w", err)
	}
	return agent, nil
}

// whyChain builds a chain and its conjunction.
type whyChain []schema.PermissionWhyLinkV1

func (c *whyChain) add(kind schema.PermissionWhyLinkKind, holds bool, yes, no string) bool {
	detail := yes
	if !holds {
		detail = no
	}
	*c = append(*c, schema.PermissionWhyLinkV1{Kind: kind, Holds: holds, Detail: detail})
	return holds
}

// all reports whether every link holds and there is at least one.
func (c whyChain) all() bool {
	if len(c) == 0 {
		return false
	}
	for _, l := range c {
		if !l.Holds {
			return false
		}
	}
	return true
}

// ExplainPermission answers who-can-and-why for principalID, action and,
// for a channel act, channelID. An unknown principal is ErrNotFound; an
// action outside the vocabulary, or a channel given for a catalog
// permission or missing for a channel act, is an error (the route refuses
// both with 400 first). A channel that does not exist answers as one the
// principal is not a member of: the chain stops at the membership link,
// exactly as for a channel that exists, so the answer tells nobody which.
func (s *Store) ExplainPermission(ctx context.Context, principalID int64, action schema.PermissionWhyAction, channelID int64) (schema.PermissionWhyResponseV1, error) {
	resp := schema.PermissionWhyResponseV1{Action: action, Principal: principalID, Channel: channelID}
	if !action.Valid() || action.ChannelAct() != (channelID > 0) {
		return resp, fmt.Errorf("store: explain %q in channel %d: not an action this server explains", action, channelID)
	}
	p, found, err := queryPrincipal(ctx, s.db, principalID)
	if err != nil {
		return resp, err
	}
	if !found {
		return resp, fmt.Errorf("store: explain for principal %d: %w", principalID, ErrNotFound)
	}
	d, err := readPermissionDocTx(ctx, s.db)
	if err != nil {
		return resp, err
	}
	var chain whyChain
	var allowed bool
	if action.ChannelAct() {
		allowed, err = s.explainChannelAct(ctx, &chain, p, d, action, channelID)
	} else {
		allowed, err = explainPermission(ctx, s.db, &chain, p, d, schema.Permission(action))
	}
	if err != nil {
		return resp, err
	}
	if chain.all() != allowed {
		return resp, fmt.Errorf("%w: %s for principal %d", errWhyDisagrees, action, principalID)
	}
	resp.Allowed, resp.Chain = allowed, chain
	return resp, nil
}

// explainPermission appends the chain of catalog permission perm for p and
// returns the decision. For a person it is principalHolds under d; for an
// agent it is the standing the admin door acts with (withAgentGrantTx, then
// principalHolds): the only place an agent's catalog permission is
// authority (ai-administrators §3.4).
func explainPermission(ctx context.Context, q execer, c *whyChain, p Principal, d permissionDoc, perm schema.Permission) (bool, error) {
	if p.Kind == PrincipalAgent {
		return explainAgentPermission(ctx, q, c, p, d, perm)
	}
	personPermissionLinks(c, p, d, perm)
	return principalHolds(p, d, perm), nil
}

// personPermissionLinks appends a person's links for perm: the owner mark
// alone for an owner; otherwise the role's cell, the brake where one can
// withhold perm, and the same for each permission perm requires.
func personPermissionLinks(c *whyChain, p Principal, d permissionDoc, perm schema.Permission) {
	if p.IsOwner() {
		c.add(schema.PermissionWhyLinkOwner, true, "an owner holds every permission, and no brake applies to an owner", "")
		return
	}
	r := PermissionRoleOf(p)
	no := fmt.Sprintf("the %s column of %s is off", r, perm)
	if d.cell(r, perm) && !d.roleHolds(r, perm) {
		no = fmt.Sprintf("the member column of %s is on, but the operator column, which bounds it, is off", perm)
	}
	c.add(schema.PermissionWhyLinkRoleCell, d.roleHolds(r, perm), fmt.Sprintf("the %s column of %s is on", r, perm), no)
	// A brake can withhold perm when it would with every brake applied.
	braked := p
	braked.VoiceAllowed, braked.MayInvite = false, false
	if brakeWithholds(braked, perm) {
		no := fmt.Sprintf("voice is switched off for this person, which withholds %s", perm)
		yes := fmt.Sprintf("voice is switched on for this person, so no brake withholds %s", perm)
		if perm == schema.PermMakeMemberLinks {
			no = "inviting is switched off for this person, which withholds make_member_links"
			yes = "inviting is switched on for this person, so no brake withholds make_member_links"
		}
		c.add(schema.PermissionWhyLinkBrake, !brakeWithholds(p, perm), yes, no)
	}
	for _, req := range perm.Requires() {
		personPermissionLinks(c, p, d, req)
	}
}

// explainAgentPermission appends an agent's links for catalog permission
// perm: its sponsor's standing, its manifest's grant and, for a grant
// listed under a sponsor who may sponsor it, whether the ceiling suspends
// it. The decision is withAgentGrantTx's, through principalHolds.
func explainAgentPermission(ctx context.Context, q execer, c *whyChain, p Principal, d permissionDoc, perm schema.Permission) (bool, error) {
	eligible, err := agentSponsorEligibleTx(ctx, q, p.ID)
	if err != nil {
		return false, err
	}
	sponsorLink(c, eligible)
	m, mErr := agentManifestTx(ctx, q, p.ID)
	listed := false
	switch {
	case errors.Is(mErr, ErrNotFound):
		c.add(schema.PermissionWhyLinkManifestGrant, false, "", "the agent has no manifest, so it holds nothing")
	case errors.Is(mErr, ErrInvalidManifest):
		c.add(schema.PermissionWhyLinkManifestGrant, false, "", "the agent's stored manifest cannot be read, so it holds nothing")
	case mErr != nil:
		return false, mErr
	default:
		listed = c.add(schema.PermissionWhyLinkManifestGrant, m.HoldsPermission(perm),
			fmt.Sprintf("the agent's manifest grants %s", perm),
			fmt.Sprintf("the agent's manifest does not grant %s", perm))
	}
	if eligible && listed {
		sp, err := agentCeilingSponsorTx(ctx, q, p.ID)
		if err != nil {
			return false, err
		}
		within, reason, err := permissionWithinCeilingTx(ctx, q, sp, perm)
		if err != nil {
			return false, err
		}
		suspendedLink(c, within, reason)
	}
	granted, err := withAgentGrantTx(ctx, q, p)
	if err != nil {
		return false, err
	}
	return principalHolds(granted, d, perm), nil
}

func sponsorLink(c *whyChain, eligible bool) {
	c.add(schema.PermissionWhyLinkSponsorCeiling, eligible,
		"the agent's sponsor may sponsor it now",
		"the agent's sponsor may not sponsor it now, so the agent holds nothing")
}

func suspendedLink(c *whyChain, within bool, reason schema.SuspendedGrantReason) {
	no := "the sponsor's ceiling suspends this grant"
	switch reason {
	case schema.SuspendedGrantSponsorLacksPermission:
		no += ": the sponsor does not hold it"
	case schema.SuspendedGrantSponsorNotMember:
		no += ": the sponsor is not a member of this channel"
	case schema.SuspendedGrantSponsorMembershipByOperatorStanding:
		no += ": the sponsor is in this channel only by operator standing"
	}
	c.add(schema.PermissionWhyLinkSuspendedGrant, within, "the grant is within the sponsor's ceiling", no)
}

// whyVoiceAgent is the voice acts' answer for an agent: no agent uses voice
// (ADR-004; every voice route refuses one) until agent voice (B4) lands.
const whyVoiceAgent = "agents don't use voice"

// explainChannelAct appends the chain of a channel act and returns the
// decision, in the order the act's route decides: membership first, so a
// principal not in the channel gets that one link and nothing more about
// the channel is said.
func (s *Store) explainChannelAct(ctx context.Context, c *whyChain, p Principal, d permissionDoc, action schema.PermissionWhyAction, channelID int64) (bool, error) {
	agent := p.Kind == PrincipalAgent
	// manage_channel: a holder of manage_channels manages every channel
	// without being in it (the channel-manager class's operator branch).
	if action == schema.PermissionWhyManageChannel {
		var sub whyChain
		holds, err := explainPermission(ctx, s.db, &sub, p, d, schema.PermManageChannels)
		if err != nil {
			return false, err
		}
		if holds || agent {
			// An agent manages a channel only through the admin door, by
			// that permission; it is never a channel manager.
			*c = append(*c, sub...)
			return holds, nil
		}
	}
	member, err := s.IsChannelMember(ctx, channelID, p.ID)
	if err != nil {
		return false, err
	}
	if !c.add(schema.PermissionWhyLinkChannelMembership, member, "is a member of this channel", "is not a member of this channel") {
		return false, nil
	}
	switch action {
	case schema.PermissionWhyRead:
		if !agent {
			return true, nil
		}
		return s.explainAgentChannelGrant(ctx, c, p, channelID, schema.CapabilityMessagesRead, schema.ChannelPermissionRead)
	case schema.PermissionWhyPost:
		allowed := true
		if agent {
			if allowed, err = s.explainAgentChannelGrant(ctx, c, p, channelID, schema.CapabilityMessagesPost, schema.ChannelPermissionPost); err != nil {
				return false, err
			}
		}
		posts, err := postingLink(ctx, s.db, c, p.ID, channelID)
		return allowed && posts, err
	case schema.PermissionWhyJoinVoice, schema.PermissionWhyTalk, schema.PermissionWhyShareScreenIn, schema.PermissionWhyUseCameraIn:
		if agent {
			c.add(schema.PermissionWhyLinkManifestGrant, false, "", whyVoiceAgent)
			return false, nil
		}
		perm := schema.PermUseVoice
		switch action {
		case schema.PermissionWhyShareScreenIn:
			perm = schema.PermShareScreen
		case schema.PermissionWhyUseCameraIn:
			perm = schema.PermUseCamera
		}
		personPermissionLinks(c, p, d, perm)
		return principalHolds(p, d, perm), nil
	case schema.PermissionWhyManageChannel:
		manages, err := s.ManagesChannel(ctx, channelID, p.ID)
		if err != nil {
			return false, err
		}
		c.add(schema.PermissionWhyLinkManagerStanding, manages, "manages this channel",
			"does not manage this channel, and does not hold manage_channels")
		return manages, nil
	case schema.PermissionWhyDecideApprovals:
		if agent {
			c.add(schema.PermissionWhyLinkManifestGrant, false, "", "agents request approvals; they never decide them")
			return false, nil
		}
		can, err := s.CanDecideApprovals(ctx, channelID, p.ID)
		if err != nil {
			return false, err
		}
		c.add(schema.PermissionWhyLinkChannelMembership, can, "holds the right to decide this channel's approvals",
			"does not hold the right to decide this channel's approvals")
		return can, nil
	}
	return false, fmt.Errorf("store: explain: no rule for %q", action)
}

// explainAgentChannelGrant appends an agent's links for capability and
// permission in channelID: its sponsor's standing, whether the manifest
// grants them (an explicit grant, or a channel it made), and whether the
// ceiling suspends what it grants. The decision is the gate's: the manifest
// the agent may use now (agentManifestWithinCeilingTx, which is what
// AgentManifestForActCeiling hands the gate) allows both.
func (s *Store) explainAgentChannelGrant(ctx context.Context, c *whyChain, p Principal, channelID int64, capability schema.Capability, perm schema.ChannelPermission) (bool, error) {
	eligible, err := agentSponsorEligibleTx(ctx, s.db, p.ID)
	if err != nil {
		return false, err
	}
	sponsorLink(c, eligible)
	stored, mErr := agentManifestTx(ctx, s.db, p.ID)
	switch {
	case errors.Is(mErr, ErrNotFound):
		c.add(schema.PermissionWhyLinkManifestGrant, false, "", "the agent has no manifest, so it holds nothing")
		return false, nil
	case errors.Is(mErr, ErrInvalidManifest):
		c.add(schema.PermissionWhyLinkManifestGrant, false, "", "the agent's stored manifest cannot be read, so it holds nothing")
		return false, nil
	case mErr != nil:
		return false, mErr
	}
	usable, err := agentManifestWithinCeilingTx(ctx, s.db, p.ID)
	if err != nil {
		return false, err
	}
	allowed := usable.Allows(capability) && usable.AllowsChannel(channelID, perm)
	listed := allowed || (stored.Allows(capability) && stored.AllowsChannel(channelID, perm))
	what := fmt.Sprintf("%s with %s in this channel", capability, perm)
	c.add(schema.PermissionWhyLinkManifestGrant, listed, "the agent's manifest grants "+what, "the agent's manifest does not grant "+what)
	if eligible && listed {
		reason := schema.SuspendedGrantReason("")
		if !allowed {
			suspended, err := suspendedGrantsTx(ctx, s.db, p.ID, stored)
			if err != nil {
				return false, err
			}
			if i := slices.IndexFunc(suspended, func(g schema.SuspendedGrantV1) bool {
				return g.ChannelID == channelID && g.ChannelPermission == perm
			}); i >= 0 {
				reason = suspended[i].Reason
			} else if i := slices.IndexFunc(suspended, func(g schema.SuspendedGrantV1) bool {
				// The capability form names no channel.
				return g.ChannelID == 0 && g.Capability == capability
			}); i >= 0 {
				reason = suspended[i].Reason
			}
		}
		suspendedLink(c, allowed, reason)
	}
	return allowed, nil
}

// postingLink appends the posting rule's link: channelWriteTx, the guard
// every post ends in (the agent's at-use check and ceiling, archived, and
// the channel's posting mode), asked without writing.
func postingLink(ctx context.Context, q execer, c *whyChain, principalID, channelID int64) (bool, error) {
	err := channelWriteTx(ctx, q, channelID, principalID, PostingAuthenticated, schema.ChannelPermissionPost)
	no := ""
	switch {
	case err == nil:
	case errors.Is(err, ErrChannelArchived):
		no = "this channel is archived"
	case errors.Is(err, ErrChannelAnnouncementOnly):
		no = "only this channel's managers may post in it"
	case errors.Is(err, ErrNotChannelMember), errors.Is(err, sql.ErrNoRows):
		no = "is not a member of this channel"
	case errors.Is(err, ErrAgentOverCeiling):
		no = "the sponsor's ceiling withholds posting in this channel"
	case errors.Is(err, ErrAgentMayNotAct):
		no = "the agent may not act now"
	default:
		return false, err
	}
	return c.add(schema.PermissionWhyLinkPostingRule, err == nil, "may post under this channel's posting rule", no), nil
}
