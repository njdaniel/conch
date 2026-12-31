package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Who writes an agent's voice grants, and what the write ends (Permissions V2
// B4c, issue #3241; docs/design/permissions-v2/03-design.md §5.2 "Who grants"
// and "Act-as and agent voice"; ADR-014 A4). The voice grants of a manifest
// are the capability voice.join and the channel permissions voice_listen and
// voice_talk. Since the sponsor's delegation (issue #3247) they follow the
// rules of every other element of a manifest:
//
//   - nobody adds one above the ceiling of the agent's sponsor
//     (voiceGrantWithinCeilingTx, checkManifestCeilingTx);
//   - an owner, by their own act, or the host adds one directly. Added by the
//     sponsor, or by an owner on a credential that somebody who is not an owner
//     made, it is held for approval (widenDirectlyTx) and the ceiling is read
//     again when the approved request is applied (ApplyAgentScopeRequest).
//     Anyone else is refused (ErrManifestWidenNotPermitted);
//   - being the sponsor gives no right over the agent's voice, and an agent
//     gives voice to nobody: only a person writes a manifest
//     (ErrManifestActorNotHuman);
//   - anyone who may narrow the manifest removes one, at once: that is the
//     ordinary narrowing write;
//   - a write that adds one ends, in its own transaction, the agent's
//     credentials and hooks behind which somebody stands who could not hold
//     the voice the manifest grants (revokeVoiceForeignAccessTx).

// isVoiceChannelPermission reports whether p is one of the voice grants on a
// channel.
func isVoiceChannelPermission(p schema.ChannelPermission) bool {
	return p == schema.ChannelPermissionVoiceListen || p == schema.ChannelPermissionVoiceTalk
}

// addedVoiceGrants lists the voice grants req holds and prev (nil: no
// manifest stored, or one that does not decode) does not, in req's order.
// What else the write adds or removes does not change the answer: a voice
// grant moved to another channel is an added one.
func addedVoiceGrants(prev *schema.AgentManifestV1, req schema.PutAgentManifestRequestV1) []schema.SuspendedGrantV1 {
	var was schema.AgentManifestV1
	if prev != nil {
		was = *prev
	}
	var added []schema.SuspendedGrantV1
	if slices.Contains(req.Capabilities, schema.CapabilityVoiceJoin) && !was.Allows(schema.CapabilityVoiceJoin) {
		added = append(added, schema.SuspendedGrantV1{Capability: schema.CapabilityVoiceJoin})
	}
	for _, g := range req.Channels {
		for _, p := range g.Permissions {
			if isVoiceChannelPermission(p) && !was.AllowsChannel(g.ChannelID, p) {
				added = append(added, schema.SuspendedGrantV1{ChannelID: g.ChannelID, ChannelPermission: p})
			}
		}
	}
	return added
}

// voiceGrantChannels lists the channels req grants voice in, each once.
func voiceGrantChannels(req schema.PutAgentManifestRequestV1) []int64 {
	var out []int64
	for _, g := range req.Channels {
		if slices.ContainsFunc(g.Permissions, isVoiceChannelPermission) && !slices.Contains(out, g.ChannelID) {
			out = append(out, g.ChannelID)
		}
	}
	return out
}

// revokeVoiceForeignAccessTx revokes agentID's live credentials and hooks
// behind which anybody stands who is neither the agent, the host nor an owner
// and who could not hold the voice req grants now, one credential_revoked or
// hook_revoked row each: revokeForeignIssuedAccessTx for a voice grant, with
// the one exception the design makes. Who could hold it holds use_voice and
// is a member of every channel req grants voice in, the ones it keeps
// included, so what is left standing covers all of the agent's voice. As
// there, everyone behind the credential is asked (issue #3415), and makers
// who cannot be told cover nothing. For a row from before made_with
// (migration 93) only its recorded issuer is known, so only they are asked.
func revokeVoiceForeignAccessTx(ctx context.Context, tx execer, actor string, agentID int64, req schema.PutAgentManifestRequestV1, now time.Time, ended *[]EndedRun) (credIDs []int64, hooks int, err error) {
	channels := voiceGrantChannels(req)
	asked := map[int64]bool{}
	covers := func(id int64) (bool, error) {
		if ok, done := asked[id]; done {
			return ok, nil
		}
		ok, err := principalCoversVoiceTx(ctx, tx, id, channels)
		if err == nil {
			asked[id] = ok
		}
		return ok, err
	}
	seen := chainSteps{}
	// A self-made credential nobody else stands behind is the agent's own,
	// whatever issued_by says, as foreignIssuedCredentialSQL has it.
	creds, err := foreignBehindTx(ctx, tx, "SELECT id FROM credentials WHERE principal_id = ? AND revoked_at IS NULL AND (self_made = 0 OR made_with > 0)", agentID,
		func(id int64) (credentialMakers, error) { return credentialMakersSeenTx(ctx, tx, seen, id, agentID) }, covers)
	if err != nil {
		return nil, 0, err
	}
	hookIDs, err := foreignBehindTx(ctx, tx, "SELECT id FROM hooks WHERE principal_id = ? AND revoked_at IS NULL", agentID,
		func(id int64) (credentialMakers, error) { return hookMakersTx(ctx, tx, seen, id) }, covers)
	if err != nil {
		return nil, 0, err
	}
	const none = "1 = 0"
	return revokeAgentAccessWhereTx(ctx, tx, actor, agentID, none+orIDs(creds), none+orIDs(hookIDs), "agent voice widened", now, ended)
}

// principalCoversVoiceTx reports whether principal id may stand behind a
// credential of an agent with voice in channels: an enabled owner now, or a
// holder of use_voice now (permittedTx, so the cell and the brake count) who
// is a member of each channel. Nobody disabled may, an owner included: what
// they made stays live when somebody else sponsors the agent, and it must not
// be heard through (the security review of issue #3242). ownerMarkTx reads
// the mark alone, for the revocations that leave a disabled owner's
// credentials be, so it is not the test here.
func principalCoversVoiceTx(ctx context.Context, tx execer, id int64, channels []int64) (bool, error) {
	p, found, err := queryPrincipal(ctx, tx, id)
	if err != nil || !found {
		return false, err
	}
	if p.IsOwner() && p.DisabledAt == nil {
		return true, nil
	}
	if ok, err := permittedTx(ctx, tx, id, schema.PermUseVoice); err != nil || !ok {
		return false, err
	}
	for _, ch := range channels {
		var one int
		switch err := tx.QueryRowContext(ctx, "SELECT 1 FROM "+liveMembers+" m WHERE m.channel_id = ? AND m.principal_id = ?", ch, id).Scan(&one); {
		case errors.Is(err, sql.ErrNoRows):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("store: read principal %d's membership of channel %d: %w", id, ch, err)
		}
	}
	return true, nil
}
