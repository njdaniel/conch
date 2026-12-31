package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Agents who hold a voice session (Permissions V2 B4e, issue #3243;
// docs/design/permissions-v2/03-design.md §5.2; ADR-014 A4). A person who
// loses voice is put out of the room and keeps their token until it runs out;
// an agent's room is rotated, because an agent that is put out may simply
// connect again. So whether an agent may still be in voice is part of what
// makes a holder valid (InvalidVoiceRooms), and is asked here with the rule
// the routes ask, agentVoiceRulingTx.

// VoiceHold is one principal's place in one voice room.
type VoiceHold struct{ RoomID, PrincipalID int64 }

// VoiceGiven is what somebody was given in a voice room: the two halves of
// voice, and the sources of a screen share and of a camera (issue #3573).
type VoiceGiven struct{ Listen, Talk, Share, Camera bool }

// Or is everything in g or in h.
func (g VoiceGiven) Or(h VoiceGiven) VoiceGiven {
	return VoiceGiven{Listen: g.Listen || h.Listen, Talk: g.Talk || h.Talk, Share: g.Share || h.Share, Camera: g.Camera || h.Camera}
}

// Lost is empty when an agent in good standing, which has v, still has the
// right to all of g, and else why its room is rotated: VoiceRotateAgentManifest
// for a half of voice, VoiceRotateAgentBrake for share_screen or use_camera.
// It asks for the right and not for a share or a camera, so ending one loses
// nothing.
func (g VoiceGiven) Lost(v AgentVoice) string {
	switch {
	case (g.Listen && !v.Listen) || (g.Talk && !v.Talk):
		return VoiceRotateAgentManifest
	case (g.Share && !v.Share) || (g.Camera && !v.Camera):
		return VoiceRotateAgentBrake
	}
	return ""
}

// InvalidVoiceRoomsGiven is InvalidVoiceRooms by a caller who knows what
// agents were given in their rooms, which the store does not record. An agent
// that still has one half of voice and was given both is then invalid too, and
// so is one that was given a screen share or a camera and no longer has the
// right to it: the token it holds, and the ones LiveKit renews from it, may
// carry what it lost. An agent that given does not name is judged without.
//
// An error means that not every holder could be judged. The rooms returned
// beside it are invalid all the same and are to be rotated; that a room is
// not among them then says nothing about it.
func (s *Store) InvalidVoiceRoomsGiven(ctx context.Context, now time.Time, given map[VoiceHold]VoiceGiven) (out []VoiceViolation, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		out, err = s.invalidVoiceRooms(ctx, tx, now, 0, given)
		return err
	})
	return out, err
}

// invalidAgentHoldersTx adds to out, the rooms already known to be invalid,
// those whose only invalid holders are agents by the rule about an agent in
// voice, and returns all of them in the order of their ids. roomID is one
// room, or 0 for every live one.
//
// A read that fails is an error, never a holder in good standing, and it
// hides nobody else: the other agents are judged, and what is invalid is
// returned with the errors, so that one bad row of an agent does not keep a
// removed member in another channel's room. The room of an agent that cannot
// be judged is not returned for that agent: nothing says it lost anything,
// and rotating would interrupt the people in it at every try for as long as
// the row is bad. The caller tries again soon, as a pass does with a
// participant it cannot judge.
func invalidAgentHoldersTx(ctx context.Context, tx execer, roomID int64, given map[VoiceHold]VoiceGiven, out []VoiceViolation) ([]VoiceViolation, error) {
	type hold struct {
		room        VoiceRoom
		agent, cred int64
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT r.id, r.channel_id, COALESCE(r.net_id, 0), r.room_name, r.created_at, h.principal_id, h.credential_id
		 FROM voice_rooms r
		 JOIN voice_room_holders h ON h.room_id = r.id
		 JOIN principals p ON p.id = h.principal_id AND p.kind = 'agent'
		 WHERE r.retired_at IS NULL AND (? = 0 OR r.id = ?)
		 ORDER BY r.id, h.principal_id, h.credential_id`, roomID, roomID)
	if err != nil {
		return out, fmt.Errorf("store: read the agents who hold voice sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var holds []hold
	for rows.Next() {
		var h hold
		var createdAt int64
		if err := rows.Scan(&h.room.ID, &h.room.ChannelID, &h.room.NetID, &h.room.RoomName, &createdAt, &h.agent, &h.cred); err != nil {
			return out, fmt.Errorf("store: read the agents who hold voice sessions: %w", err)
		}
		h.room.CreatedAt = time.UnixMilli(createdAt)
		holds = append(holds, h)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("store: read the agents who hold voice sessions: %w", err)
	}
	if err := rows.Close(); err != nil {
		return out, fmt.Errorf("store: read the agents who hold voice sessions: %w", err)
	}
	invalid := make(map[int64]bool, len(out))
	for _, v := range out {
		invalid[v.Room.ID] = true
	}
	var failure error
	for _, h := range holds {
		if invalid[h.room.ID] {
			continue // one reason is enough, and one rotation is all there is
		}
		v, err := agentVoiceRulingTx(ctx, tx, h.agent, h.room.ChannelID, h.cred)
		if err != nil {
			failure = errors.Join(failure, fmt.Errorf("store: judge agent %d in the voice of channel %d: %w", h.agent, h.room.ChannelID, err))
			if ctx.Err() != nil {
				break // nor can any other be read
			}
			continue
		}
		reason := v.Loss
		if reason == "" {
			reason = given[VoiceHold{RoomID: h.room.ID, PrincipalID: h.agent}].Lost(v)
		}
		if reason != "" {
			invalid[h.room.ID] = true
			out = append(out, VoiceViolation{Room: h.room, Reason: reason})
		}
	}
	slices.SortFunc(out, func(a, b VoiceViolation) int { return cmp.Compare(a.Room.ID, b.Room.ID) })
	return out, failure
}

// AgentVoiceHeld is AgentVoiceIn for an agent found in channelID's voice,
// where no request says which credential it came with: it is judged by every
// credential a session of its live room was issued under, and any that may
// not stand is its answer, since the room is then rotated in any case. One
// that is not live (CredentialLive) is VoiceRotateRevoked, also when it ran
// out; the rotation says which. found is false when it has no session there,
// so that nothing speaks for it.
func (s *Store) AgentVoiceHeld(ctx context.Context, agentID, channelID int64) (v AgentVoice, found bool, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		creds, err := idsTx(ctx, tx,
			`SELECT DISTINCT h.credential_id FROM voice_rooms r JOIN voice_room_holders h ON h.room_id = r.id
			 WHERE r.channel_id = ? AND r.net_id IS NULL AND r.retired_at IS NULL AND h.principal_id = ?
			 ORDER BY h.credential_id`, channelID, agentID)
		if err != nil {
			return fmt.Errorf("store: read agent %d's voice sessions in channel %d: %w", agentID, channelID, err)
		}
		for _, cred := range creds {
			found = true
			live, err := credentialLiveTx(ctx, tx, cred, currentAuthSQL)
			if err != nil {
				return err
			}
			if !live {
				v = AgentVoice{Loss: VoiceRotateRevoked}
				return nil
			}
			if v, err = agentVoiceRulingTx(ctx, tx, agentID, channelID, cred); err != nil || v.Loss != "" {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return AgentVoice{}, false, err
	}
	return v, found, nil
}

// AgentsAmong is those of ids who are agents, ascending.
func (s *Store) AgentsAmong(ctx context.Context, ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("store: find agents: %w", err)
	}
	out, err := idsTx(ctx, s.db,
		`SELECT id FROM principals WHERE kind = 'agent' AND id IN (SELECT value FROM json_each(?)) ORDER BY id`, string(list))
	if err != nil {
		return nil, fmt.Errorf("store: find agents: %w", err)
	}
	return out, nil
}

// AgentVoiceIssuers is who stands behind the sessions agent agentID was issued
// in voice room roomID, for its voice_joined row: of each credential, the
// nearest principal but the agent (AgentVoice.Issuer), each once, ascending.
// LiveKit does not say which session a connection came with, so all of them
// are named. It is empty when the agent or the host made every one, and an
// error when nobody can be named: it has no session there, or the makers of one
// are not on record. Such an agent is refused, and a pass asks about it only
// when it could not remove it.
func (s *Store) AgentVoiceIssuers(ctx context.Context, agentID, roomID int64) (issuers []int64, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		creds, err := idsTx(ctx, tx,
			`SELECT credential_id FROM voice_room_holders WHERE room_id = ? AND principal_id = ? ORDER BY credential_id`, roomID, agentID)
		if err != nil {
			return fmt.Errorf("store: read agent %d's sessions in voice room %d: %w", agentID, roomID, err)
		}
		if len(creds) == 0 {
			return fmt.Errorf("store: agent %d has no session in voice room %d", agentID, roomID)
		}
		for _, cred := range creds {
			makers, err := voiceMakersTx(ctx, tx, cred, agentID)
			switch {
			case err != nil:
				return err
			case makers.unknown:
				return fmt.Errorf("store: who stands behind credential %d of agent %d is not on record", cred, agentID)
			}
			if id := makers.nearest(); id != 0 {
				issuers = append(issuers, id)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(issuers)
	return slices.Compact(issuers), nil
}
