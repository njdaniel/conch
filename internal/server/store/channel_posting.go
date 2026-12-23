package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/njdaniel/conch/pkg/schema"
)

// PostingOrigin records how the server established a sender's identity.
type PostingOrigin uint8

const (
	PostingUnverified PostingOrigin = iota
	PostingAuthenticated
	PostingWebhook
)

func postingOrigin(origins []PostingOrigin) PostingOrigin {
	if len(origins) == 0 {
		return PostingUnverified
	}
	return origins[0]
}

// ErrChannelAnnouncementOnly is a write refused by a channel's posting mode.
var ErrChannelAnnouncementOnly = errors.New("store: channel is announcement only")

// CheckChannelPosting is the early posting check for an already visible
// channel. The write transaction independently checks the current policy.
func (s *Store) CheckChannelPosting(ctx context.Context, channel Channel, authorID int64, origin PostingOrigin) error {
	if channel.Archived() {
		return ErrChannelArchived
	}
	return checkPostingStanding(ctx, s.db, channel.ID, channel.Posting, authorID, origin)
}

// channelPostingTx is the posting guard every channel write ends in. It
// first refuses an agent that may not act now (agentMayActTx, issue #3148),
// or whose grant in the channel is above its sponsor's ceiling now
// (agentMayActInChannelTx, issue #3150), in the same transaction as the
// write.
func channelPostingTx(ctx context.Context, tx execer, channelID, authorID int64, origin PostingOrigin) error {
	return channelWriteTx(ctx, tx, channelID, authorID, origin, schema.ChannelPermissionPost)
}

// channelWriteTx is channelPostingTx for a write that needs permission in
// the channel (agentMayWriteInChannelTx, issue #3152): a net post, a whisper
// or an upload names its own, which a channel the agent created gives it no
// implicit grant of.
func channelWriteTx(ctx context.Context, tx execer, channelID, authorID int64, origin PostingOrigin, permission schema.ChannelPermission) error {
	if err := agentMayWriteInChannelTx(ctx, tx, authorID, channelID, permission); err != nil {
		return err
	}
	var mode schema.ChannelPosting
	var archived sql.NullInt64
	switch err := tx.QueryRowContext(ctx, "SELECT posting, archived_at FROM channels WHERE id = ?", channelID).Scan(&mode, &archived); {
	case errors.Is(err, sql.ErrNoRows):
		// Leave the missing-channel answer to the caller or foreign key,
		// as the archived guard does.
		return nil
	case err != nil:
		return fmt.Errorf("store: read posting policy of channel %d: %w", channelID, err)
	}
	if archived.Valid {
		return ErrChannelArchived
	}
	return checkPostingStanding(ctx, tx, channelID, mode, authorID, origin)
}

func checkPostingStanding(ctx context.Context, q execer, channelID int64, mode schema.ChannelPosting, authorID int64, origin PostingOrigin) error {
	if mode != schema.ChannelPostingManagers {
		return nil
	}
	if origin != PostingAuthenticated {
		return ErrChannelAnnouncementOnly
	}
	member, err := channelMemberTx(ctx, q, channelID, authorID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotChannelMember
	}
	if err != nil {
		return err
	}
	p, found, err := queryPrincipal(ctx, q, authorID)
	if err != nil {
		return err
	}
	if !found || p.DisabledAt != nil {
		return ErrNotChannelMember
	}
	switch p.Kind {
	case PrincipalHuman:
		if !p.guestTarget() && (p.Role == RoleOperator || member.Manages) {
			return nil
		}
	case PrincipalAgent:
		m, err := agentManifestTx(ctx, q, authorID)
		if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInvalidManifest) {
			return err
		}
		if m.Allows(schema.CapabilityMessagesPost) && m.AllowsChannel(channelID, schema.ChannelPermissionPost) {
			return nil
		}
	}
	return ErrChannelAnnouncementOnly
}

// scopedPostPermission is the channel permission a post to audience needs:
// post_net for a net, whisper for a whisper (whisper_agent is decided by the
// gate, and is no implicit grant either), post for anything else.
func scopedPostPermission(audience schema.Audience) schema.ChannelPermission {
	switch audience.Kind {
	case schema.AudienceKindNet:
		return schema.ChannelPermissionPostNet
	case schema.AudienceKindPrincipals:
		return schema.ChannelPermissionWhisper
	default:
		return schema.ChannelPermissionPost
	}
}
