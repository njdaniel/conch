package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/njdaniel/conch/pkg/schema"
)

// What an agent may do in voice (Permissions V2 B4d, issue #3242;
// docs/design/permissions-v2/03-design.md §5.2; ADR-014 A4). permittedTx
// answers false for an agent and use_voice, share_screen or use_camera, and
// stays so: none of them is an agent-grantable permission. The voice routes
// ask the two questions here instead, and nothing else does:
//
//   - AgentMediaHeld: may a member do this act on this server, and is this
//     agent's own voice switch on? It is the ceiling: what is taken from
//     every member is taken from every agent.
//   - AgentVoiceIn: does this agent's manifest give it voice in this
//     channel, and may everybody behind the credential it came with stand
//     behind an agent with voice there?
//
// Everything is read from this community's own database, at the time of the
// request; nothing is cached.

// agentMediaPermission reports whether perm is one agentMediaHeldTx decides.
func agentMediaPermission(perm schema.Permission) bool {
	return perm == schema.PermUseVoice || perm == schema.PermShareScreen || perm == schema.PermUseCamera
}

// agentMediaHeldTx reports whether agent agentID holds perm, which must be
// use_voice, share_screen or use_camera: the member column's cell, and what
// perm requires, and the agent's own voice_allowed, now. The operator column
// is never read, whatever role the agent has. It asks principalHolds about a
// member with the agent's switch, so an agent's answer is a member's by
// construction. Any other permission, a principal that is not an agent, and
// a disabled or hidden agent answer false.
func agentMediaHeldTx(ctx context.Context, tx execer, agentID int64, perm schema.Permission) (bool, error) {
	if !agentMediaPermission(perm) {
		return false, nil
	}
	held, err := agentMediaTx(ctx, tx, agentID)
	if err != nil {
		return false, err
	}
	return held(perm), nil
}

// agentMediaTx is agentMediaHeldTx for every one of the three permissions,
// answered from one read of the agent and the document.
func agentMediaTx(ctx context.Context, tx execer, agentID int64) (held func(schema.Permission) bool, err error) {
	none := func(schema.Permission) bool { return false }
	p, found, err := queryPrincipal(ctx, tx, agentID)
	if err != nil || !found {
		return none, err
	}
	if p.Kind != PrincipalAgent || p.guestTarget() || p.DisabledAt != nil || p.HiddenAt != nil {
		return none, nil
	}
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return none, err
	}
	member := Principal{ID: p.ID, Kind: PrincipalHuman, Role: RoleMember, VoiceAllowed: p.VoiceAllowed}
	return func(perm schema.Permission) bool {
		return agentMediaPermission(perm) && principalHolds(member, d, perm)
	}, nil
}

// AgentMediaHeld is agentMediaHeldTx in a read of its own.
func (s *Store) AgentMediaHeld(ctx context.Context, agentID int64, perm schema.Permission) (held bool, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		held, err = agentMediaHeldTx(ctx, tx, agentID, perm)
		return err
	})
	return held && err == nil, err
}

// AgentVoice is what an agent may do in the voice of one channel, for a
// request that came with one of its credentials. The zero value is nothing.
type AgentVoice struct {
	// Listen is voice_listen and Talk is voice_talk, each with voice.join,
	// in the manifest as the sponsor's ceiling leaves it.
	Listen, Talk bool
	// MakersUnknown says the agent has a grant here, but who stands behind
	// the credential is not on record: it, or one it was made with, is from
	// before made_with (migration 93), or its chain does not add up. Listen
	// and Talk are then false: the agent needs a new credential.
	MakersUnknown bool
	// Issuer is the nearest principal but the agent who stands behind the
	// credential, 0 when the agent or the host made it.
	Issuer int64
	// Manifest is the manifest the answer was read from, for its rate limit
	// on voice.join. Empty when the agent has nothing here.
	Manifest schema.AgentManifestV1
	// Held is use_voice as AgentMediaHeld answers it: what every member
	// holds, and the agent's own switch. It does not change Listen or Talk,
	// because a route answers its loss with another refusal.
	Held bool
	// Share is share_screen and Camera use_camera, as AgentMediaHeld answers
	// them. Neither is a condition of being in voice: a loss counts only for
	// an agent that was given the source (VoiceGiven.Lost).
	Share, Camera bool
	// Loss is empty when all of it holds, and else why the agent may not be
	// in the channel's voice (VoiceRotateAgent...). It is what a pass and the
	// rotation's rule go by, where a route goes by the fields above.
	Loss string
}

// Any reports whether the agent may be in the channel's voice at all.
func (v AgentVoice) Any() bool { return v.Listen || v.Talk }

// AgentVoiceIn reports what agent agentID may do in channelID's voice now
// with credential credID: agentVoiceRulingTx, the one rule about an agent in
// voice, in a read of its own. Listen and Talk are false unless all of these
// hold: the agent is not disabled or hidden; it is a member of the channel,
// which is not a temporary room (issue #3249 decides those); its manifest,
// within its sponsor's ceiling, holds voice.join and voice_listen or
// voice_talk there; and everyone who stands behind the credential, not only
// whoever made it last (issue #3415), is the agent, the host, an enabled
// owner, or a holder of use_voice now who is a member of the channel
// (principalCoversVoiceTx, which decides what a voice grant leaves standing).
// No manifest, and one that does not decode, is nothing. An error is never an
// allow.
//
// It does not say whether the credential is still live: the caller asks
// CredentialLive, as it does for a person.
func (s *Store) AgentVoiceIn(ctx context.Context, agentID, channelID, credID int64) (v AgentVoice, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		v, err = agentVoiceRulingTx(ctx, tx, agentID, channelID, credID)
		return err
	})
	if err != nil {
		return AgentVoice{}, err
	}
	return v, nil
}

// AgentVoiceChannels is AgentVoiceIn for every channel at once: the ids of
// the channels agentID may be in voice in now with credID, ascending. any
// is what AgentVoiceIn would say of the agent's voice as a whole: Listen and
// Talk whether it has each in some channel, and MakersUnknown when that is
// all that keeps it from one.
func (s *Store) AgentVoiceChannels(ctx context.Context, agentID, credID int64) (ids []int64, anywhere AgentVoice, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		m, ok, err := agentVoiceManifestTx(ctx, tx, agentID)
		if err != nil || !ok {
			return err
		}
		makers, err := voiceMakersTx(ctx, tx, credID, agentID)
		if err != nil {
			return err
		}
		for _, g := range m.Channels {
			v, err := agentVoiceInTx(ctx, tx, agentID, g.ChannelID, m, makers)
			if err != nil {
				return err
			}
			anywhere.MakersUnknown = anywhere.MakersUnknown || v.MakersUnknown
			if !v.Any() {
				continue
			}
			anywhere.Listen, anywhere.Talk = anywhere.Listen || v.Listen, anywhere.Talk || v.Talk
			anywhere.Issuer, anywhere.Manifest = v.Issuer, v.Manifest
			ids = append(ids, g.ChannelID)
		}
		return nil
	})
	if err != nil {
		return nil, AgentVoice{}, err
	}
	slices.Sort(ids)
	return slices.Compact(ids), anywhere, nil
}

// AgentVoiceJoin is the manifest of an agent that holds voice.join now, for
// the one voice route that names no channel and shows none, the agent's own
// voice preferences. ok is false for an agent without it, or without the
// standing to act.
func (s *Store) AgentVoiceJoin(ctx context.Context, agentID int64) (m schema.AgentManifestV1, ok bool, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		m, ok, err = agentVoiceManifestTx(ctx, tx, agentID)
		return err
	})
	if err != nil {
		return schema.AgentManifestV1{}, false, err
	}
	return m, ok, nil
}

// AgentVoiceGrants is whether principalID is an agent, and which halves of
// voice its manifest, within its sponsor's ceiling, holds in channelID now.
// Both are false for an agent that may not act, and nothing is asked of a
// credential: it bounds a permission being written for somebody already in
// the room, and admits nobody.
func (s *Store) AgentVoiceGrants(ctx context.Context, principalID, channelID int64) (agent, listen, talk bool, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		p, found, err := queryPrincipal(ctx, tx, principalID)
		if err != nil || !found || p.Kind != PrincipalAgent {
			return err
		}
		agent = true
		m, ok, err := agentVoiceManifestTx(ctx, tx, principalID)
		if err != nil || !ok {
			return err
		}
		listen = m.AllowsChannel(channelID, schema.ChannelPermissionVoiceListen)
		talk = m.AllowsChannel(channelID, schema.ChannelPermissionVoiceTalk)
		return nil
	})
	if err != nil {
		return false, false, false, err
	}
	return agent, listen, talk, nil
}

// agentVoiceManifestTx is agentID's manifest within its sponsor's ceiling,
// and ok, when the agent may act and the manifest holds voice.join.
func agentVoiceManifestTx(ctx context.Context, tx execer, agentID int64) (schema.AgentManifestV1, bool, error) {
	p, found, err := queryPrincipal(ctx, tx, agentID)
	if err != nil {
		return schema.AgentManifestV1{}, false, err
	}
	if !found || p.Kind != PrincipalAgent || p.guestTarget() || p.DisabledAt != nil || p.HiddenAt != nil {
		return schema.AgentManifestV1{}, false, nil
	}
	m, err := agentManifestWithinCeilingTx(ctx, tx, agentID)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
		return schema.AgentManifestV1{}, false, nil
	case err != nil:
		return schema.AgentManifestV1{}, false, err
	case !m.Allows(schema.CapabilityVoiceJoin):
		return schema.AgentManifestV1{}, false, nil
	}
	return m, true, nil
}

// agentVoiceRulingTx is the one rule about an agent in a channel's voice with
// one of its credentials (issue #3243). The routes ask it (AgentVoiceIn), and
// so do a pass, about somebody connected (AgentVoiceHeld), and the rotation,
// about somebody who holds a token (invalidAgentHoldersTx): an agent a route
// lets in is therefore never one the next check turns its room over for.
//
// When more than one thing is wrong, Loss names the manifest first, then
// what members hold and the agent's switch, then the makers: a cell switched
// off for everybody is what happened, also to whoever made the credential.
func agentVoiceRulingTx(ctx context.Context, tx execer, agentID, channelID, credID int64) (AgentVoice, error) {
	m, ok, err := agentVoiceManifestTx(ctx, tx, agentID)
	if err != nil {
		return AgentVoice{}, err
	}
	if !ok {
		return AgentVoice{Loss: VoiceRotateAgentManifest}, nil
	}
	makers, err := voiceMakersTx(ctx, tx, credID, agentID)
	if err != nil {
		return AgentVoice{}, err
	}
	v, err := agentVoiceInTx(ctx, tx, agentID, channelID, m, makers)
	if err != nil {
		return AgentVoice{}, err
	}
	held, err := agentMediaTx(ctx, tx, agentID)
	if err != nil {
		return AgentVoice{}, err
	}
	v.Held, v.Share, v.Camera = held(schema.PermUseVoice), held(schema.PermShareScreen), held(schema.PermUseCamera)
	if !v.Held && v.Loss != VoiceRotateAgentManifest {
		v.Loss = VoiceRotateAgentBrake
	}
	return v, nil
}

// agentVoiceInTx is AgentVoiceIn once the manifest, which holds voice.join,
// and the credential's makers are read. It sets Loss for what it asks about.
func agentVoiceInTx(ctx context.Context, tx execer, agentID, channelID int64, m schema.AgentManifestV1, makers credentialMakers) (AgentVoice, error) {
	listen := m.AllowsChannel(channelID, schema.ChannelPermissionVoiceListen)
	talk := m.AllowsChannel(channelID, schema.ChannelPermissionVoiceTalk)
	none := AgentVoice{Loss: VoiceRotateAgentManifest}
	if !listen && !talk {
		return none, nil
	}
	var temporary bool
	switch err := tx.QueryRowContext(ctx,
		"SELECT COALESCE(c.temporary, 0) FROM channels c JOIN "+liveMembers+" m ON m.channel_id = c.id AND m.principal_id = ? WHERE c.id = ?",
		agentID, channelID).Scan(&temporary); {
	case errors.Is(err, sql.ErrNoRows):
		return none, nil
	case err != nil:
		return AgentVoice{}, fmt.Errorf("store: read agent %d's place in channel %d: %w", agentID, channelID, err)
	case temporary:
		return none, nil
	}
	if makers.unknown {
		return AgentVoice{MakersUnknown: true, Loss: VoiceRotateAgentIssuer}, nil
	}
	covered, err := makers.every(func(id int64) (bool, error) {
		return principalCoversVoiceTx(ctx, tx, id, []int64{channelID})
	})
	if err != nil {
		return AgentVoice{}, err
	}
	if !covered {
		return AgentVoice{Loss: VoiceRotateAgentIssuer}, nil
	}
	return AgentVoice{Listen: listen, Talk: talk, Issuer: makers.nearest(), Manifest: m}, nil
}

// voiceMakersTx is credentialMakersTx for a credential used for voice, where
// a step from before made_with (migration 93) counts as unknown makers:
// credentialMakersTx ends its walk there and answers with whom it found, and
// voice asks for everyone (the security review of issue #3242).
func voiceMakersTx(ctx context.Context, tx execer, credID, agentID int64) (credentialMakers, error) {
	seen := chainSteps{}
	makers, err := credentialMakersSeenTx(ctx, tx, seen, credID, agentID)
	if err != nil {
		return credentialMakers{unknown: true}, err
	}
	for _, step := range seen {
		makers.unknown = makers.unknown || !step.madeWith.Valid
	}
	return makers, nil
}
