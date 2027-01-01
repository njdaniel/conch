package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The profiled-bot read contract, slice SB3 (issue #2926, epic #2915;
// ADR-023, docs/design/server-chatbots.md §2.2, §2.4 and §2.5; threat model
// T1, T9 and T11): the channel bot policy, the membership epochs and the
// server-held checkpoint cursors. What reads messages or runs for the
// contract (the frame gate, the context, the bound writes) is in audience.go,
// the one file that reads those tables (TestOnlyAudienceGoReadsMessageRows,
// TestOnlyAudienceGoReadsRunRows).

// botContractMigration is migration 79.
var botContractMigration = []string{
	// One reply per (bot, trigger) (design §2.2(5)). Only a profiled bot's
	// reply sets the column, so the partial index holds those rows alone.
	`ALTER TABLE messages ADD COLUMN bot_in_reply_to INTEGER REFERENCES messages (id)`,
	`CREATE UNIQUE INDEX messages_bot_reply ON messages (author_id, bot_in_reply_to) WHERE bot_in_reply_to IS NOT NULL`,
	// Once set, the trigger a reply answers never changes.
	`CREATE TRIGGER messages_bot_reply_fixed BEFORE UPDATE OF bot_in_reply_to ON messages
WHEN OLD.bot_in_reply_to IS NOT NULL AND NEW.bot_in_reply_to IS NOT OLD.bot_in_reply_to
BEGIN SELECT RAISE(ABORT, 'a bot reply answers one trigger'); END`,
	// One run per (bot, trigger), and the profile revision it was started
	// under, which update_run and post_activity inherit.
	`ALTER TABLE runs ADD COLUMN bot_trigger_id INTEGER REFERENCES messages (id)`,
	`ALTER TABLE runs ADD COLUMN bot_revision INTEGER`,
	`CREATE UNIQUE INDEX runs_bot_trigger ON runs (principal_id, bot_trigger_id) WHERE bot_trigger_id IS NOT NULL`,
	// The channel bot policy (design §2.5). A channel with no row has its
	// defaults: any when public, self_hosted_only when private, always_on
	// off, no opt-ins.
	`CREATE TABLE channel_bot_policies (
	channel_id INTEGER PRIMARY KEY REFERENCES channels (id),
	bots       TEXT    NOT NULL CHECK (bots IN ('off', 'self_hosted_only', 'any')),
	always_on  INTEGER NOT NULL CHECK (always_on IN (0, 1)),
	updated_at INTEGER NOT NULL
)`,
	// Hosted opt-ins, each bound to the provider_id the channel was told of.
	// A provider_id change deletes the bot's rows everywhere (design §2.5).
	`CREATE TABLE channel_bot_opt_ins (
	channel_id  INTEGER NOT NULL REFERENCES channels (id),
	bot_id      INTEGER NOT NULL REFERENCES principals (id),
	provider_id TEXT    NOT NULL,
	created_at  INTEGER NOT NULL,
	PRIMARY KEY (channel_id, bot_id)
)`,
	`CREATE INDEX channel_bot_opt_ins_by_bot ON channel_bot_opt_ins (bot_id)`,
	// The membership epoch (design §2.4): a new one at every join, kept
	// across removals so a re-add never reuses an epoch. A membership from
	// before this migration has epoch 0.
	//
	// Every join passes through this trigger. A profiled bot's join notice
	// (design §2.5, "a bot joined"; issue #3189) is written by the
	// channel_members_bot_joined trigger beside it (migration 90,
	// channel_notices.go), and by PutBotProfile for each channel an agent
	// is already in when a profile is first attached.
	`CREATE TABLE channel_member_epochs (
	channel_id   INTEGER NOT NULL,
	principal_id INTEGER NOT NULL,
	epoch        INTEGER NOT NULL CHECK (epoch >= 1),
	PRIMARY KEY (channel_id, principal_id)
)`,
	`CREATE TRIGGER channel_members_epoch AFTER INSERT ON channel_members
BEGIN
	INSERT OR REPLACE INTO channel_member_epochs (channel_id, principal_id, epoch)
	VALUES (NEW.channel_id, NEW.principal_id,
	        COALESCE((SELECT e.epoch FROM channel_member_epochs e
	                  WHERE e.channel_id = NEW.channel_id AND e.principal_id = NEW.principal_id), 0) + 1);
END`,
	// The server-held checkpoint of each (bot, channel) (design §2.4): never
	// sent to the worker. Deleted in the membership-removal transaction, and
	// written only while its epoch is the membership's.
	`CREATE TABLE bot_cursors (
	bot_id     INTEGER NOT NULL REFERENCES principals (id),
	channel_id INTEGER NOT NULL REFERENCES channels (id),
	epoch      INTEGER NOT NULL,
	cursor     INTEGER NOT NULL CHECK (cursor >= 0),
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (bot_id, channel_id)
)`,
}

// Errors of the profiled-bot contract. Each maps to one error code of TM T13
// in internal/server.
var (
	// ErrBotHostedUnavailable: the bot is hosted, and hosted delivery is
	// closed on this server (bot_hosted_unavailable). Until SB10 it always is.
	ErrBotHostedUnavailable = errors.New("store: hosted bot delivery is closed")
	// ErrBotPolicyOff: the channel's bot policy is off (bot_policy_off).
	ErrBotPolicyOff = errors.New("store: the channel admits no bots")
	// ErrBotNotInvoked: the message does not, or no longer, invoke the bot
	// (bot_not_invoked).
	ErrBotNotInvoked = errors.New("store: the message does not invoke the bot")
	// ErrBotTriggerNotFound: the trigger is unknown, in another channel,
	// removed, or not one the bot can see (404).
	ErrBotTriggerNotFound = errors.New("store: bot trigger not found")
	// ErrBotNoReadGrant: the bot's manifest does not grant messages.read with
	// read in the channel.
	ErrBotNoReadGrant = errors.New("store: the bot may not read the channel")
	// ErrBotReadSuspended: the bot's manifest does grant it, and its sponsor's
	// ceiling suspends the grant now, or the sponsor may not sponsor at all
	// (issue #3417). It matches ErrBotNoReadGrant, and the bot is answered
	// the same; the audit row alone says sponsor_ceiling.
	ErrBotReadSuspended = fmt.Errorf("%w: the grant is above its sponsor's ceiling", ErrBotNoReadGrant)
	// ErrBotNoWriteGrant: the bot's manifest does not grant messages.post
	// with the permission its reply needs in the channel (post, or whisper
	// for a whisper trigger's reply).
	ErrBotNoWriteGrant = errors.New("store: the bot may not reply in the channel")
	// ErrBotInvokerGone: the trigger's author has left the channel, is
	// disabled, or can no longer see the trigger (bot_invoker_gone).
	ErrBotInvokerGone = errors.New("store: the bot's invoker is gone")
	// ErrBotProfileChanged: the revision a write or context read carries is
	// not the profile's (bot_profile_changed).
	ErrBotProfileChanged = errors.New("store: the bot profile changed")
	// ErrBotAlreadyReplied: the bot already replied to, or started a run for,
	// the trigger (bot_already_replied).
	ErrBotAlreadyReplied = errors.New("store: the bot already answered this trigger")
	// ErrBotAudience: the reply would not be a thread reply on the trigger's
	// effective root, to a subset of the trigger's readers (bot_audience).
	ErrBotAudience = errors.New("store: the bot reply is not within its trigger's audience")
	// ErrBotUnbound: a profiled bot's write that names no trigger, or a run of
	// a profiled bot that has none.
	ErrBotUnbound = errors.New("store: a server bot's write must answer a trigger")
	// ErrBotCursorStale: a cursor write whose membership epoch is no longer
	// the bot's membership of the channel.
	ErrBotCursorStale = errors.New("store: the bot's membership changed")
	// ErrBotOptInNotBot: a hosted opt-in names a principal with no profile.
	ErrBotOptInNotBot = errors.New("store: a hosted opt-in names a principal that is not a server bot")
)

// BotStaleTrigger is how old a trigger may be and still be delivered by a
// replay or a sweep (design §2.4, "Stale triggers").
const BotStaleTrigger = 10 * time.Minute

// channelBotPolicyTx reads channelID's bot policy, with its defaults when none
// is stored (design §2.5). Opt-ins are listed by bot id.
func channelBotPolicyTx(ctx context.Context, tx execer, channelID int64) (schema.ChannelBotPolicyV1, error) {
	p := schema.ChannelBotPolicyV1{Schema: schema.ChannelBotPolicySchemaV1, ChannelID: channelID}
	var visibility string
	switch err := tx.QueryRowContext(ctx, "SELECT visibility FROM channels WHERE id = ?", channelID).Scan(&visibility); {
	case errors.Is(err, sql.ErrNoRows):
		return schema.ChannelBotPolicyV1{}, fmt.Errorf("store: channel %d: %w", channelID, ErrNotFound)
	case err != nil:
		return schema.ChannelBotPolicyV1{}, fmt.Errorf("store: read channel %d: %w", channelID, err)
	}
	var bots string
	var alwaysOn int
	switch err := tx.QueryRowContext(ctx,
		"SELECT bots, always_on FROM channel_bot_policies WHERE channel_id = ?", channelID).Scan(&bots, &alwaysOn); {
	case errors.Is(err, sql.ErrNoRows):
		p.Bots = schema.DefaultChannelBotsPolicy(schema.ChannelVisibility(visibility) == schema.ChannelPrivate)
	case err != nil:
		return schema.ChannelBotPolicyV1{}, fmt.Errorf("store: read bot policy of channel %d: %w", channelID, err)
	default:
		p.Bots = schema.ChannelBotsPolicy(bots)
		p.AlwaysOn = alwaysOn == 1
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT bot_id, provider_id FROM channel_bot_opt_ins WHERE channel_id = ? ORDER BY bot_id", channelID)
	if err != nil {
		return schema.ChannelBotPolicyV1{}, fmt.Errorf("store: read opt-ins of channel %d: %w", channelID, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var o schema.BotHostedOptInV1
		if err := rows.Scan(&o.BotID, &o.ProviderID); err != nil {
			return schema.ChannelBotPolicyV1{}, fmt.Errorf("store: read opt-ins of channel %d: %w", channelID, err)
		}
		p.HostedOptIns = append(p.HostedOptIns, o)
	}
	if err := rows.Err(); err != nil {
		return schema.ChannelBotPolicyV1{}, fmt.Errorf("store: read opt-ins of channel %d: %w", channelID, err)
	}
	// A stored policy is served only if it is valid (fail closed).
	if err := p.Validate(); err != nil {
		return schema.ChannelBotPolicyV1{}, fmt.Errorf("store: bot policy of channel %d is invalid: %w", channelID, err)
	}
	return p, nil
}

// ChannelBotPolicy reads channelID's bot policy, its defaults when none is
// stored, or ErrNotFound for an unknown channel.
func (s *Store) ChannelBotPolicy(ctx context.Context, channelID int64) (schema.ChannelBotPolicyV1, error) {
	return channelBotPolicyTx(ctx, s.db, channelID)
}

// ChannelBotPolicyWrite is what PutChannelBotPolicy did.
type ChannelBotPolicyWrite struct {
	Policy schema.ChannelBotPolicyV1
	// Changed is false when the request restated the stored policy; nothing
	// was written, audited or posted as a notice then. When true, one
	// bot_policy_changed notice was written in the channel.
	Changed bool
	// Bots are the profiled bots that are members of the channel: the
	// sockets a change drops.
	Bots []int64
}

// PutChannelBotPolicy replaces channelID's bot policy with req, as actor, in
// one transaction (design §2.5). Every opt-in must name a profiled bot
// (ErrBotOptInNotBot); its provider_id is kept as given, and acts only while
// it is the bot's current one. A change is audited bot_channel_policy_changed,
// naming what changed, never a persona. Who may write it is the route's
// (a channel manager, or manage_channels).
func (s *Store) PutChannelBotPolicy(ctx context.Context, actor string, channelID int64, req schema.PutChannelBotPolicyRequestV1, now time.Time) (ChannelBotPolicyWrite, error) {
	if err := req.Validate(); err != nil {
		return ChannelBotPolicyWrite{}, err
	}
	now = now.Truncate(time.Millisecond)
	var out ChannelBotPolicyWrite
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out = ChannelBotPolicyWrite{}
		// The table refuses a room by name; this holds when one took the
		// name since (issue #3235).
		if err := refuseRoomTx(ctx, tx, channelID, "a temporary room has no bot policy"); err != nil {
			return err
		}
		prev, err := channelBotPolicyTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		for _, o := range req.HostedOptIns {
			bot, err := botStatusTx(ctx, tx, o.BotID)
			if err != nil {
				return err
			}
			if !bot.Profiled {
				return ErrBotOptInNotBot
			}
		}
		next := schema.ChannelBotPolicyV1{Schema: schema.ChannelBotPolicySchemaV1, ChannelID: channelID,
			Bots: req.Bots, AlwaysOn: req.AlwaysOn, HostedOptIns: slices.Clone(req.HostedOptIns)}
		slices.SortFunc(next.HostedOptIns, func(a, b schema.BotHostedOptInV1) int { return int(a.BotID - b.BotID) })
		if len(next.HostedOptIns) == 0 {
			next.HostedOptIns = nil
		}
		changed := channelBotPolicyChanges(prev, next)
		out.Policy = next
		if len(changed) == 0 {
			return nil
		}
		out.Changed = true
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO channel_bot_policies (channel_id, bots, always_on, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT (channel_id) DO UPDATE SET bots = excluded.bots, always_on = excluded.always_on, updated_at = excluded.updated_at`,
			channelID, string(next.Bots), boolInt(next.AlwaysOn), now.UnixMilli()); err != nil {
			return fmt.Errorf("store: put bot policy of channel %d: %w", channelID, err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM channel_bot_opt_ins WHERE channel_id = ?", channelID); err != nil {
			return fmt.Errorf("store: put bot policy of channel %d: %w", channelID, err)
		}
		for _, o := range next.HostedOptIns {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO channel_bot_opt_ins (channel_id, bot_id, provider_id, created_at) VALUES (?, ?, ?, ?)",
				channelID, o.BotID, o.ProviderID, now.UnixMilli()); err != nil {
				return fmt.Errorf("store: put bot policy of channel %d: %w", channelID, err)
			}
		}
		detail := fmt.Sprintf("fields=%s bots=%s always_on=%t opt_ins=%s",
			strings.Join(changed, ","), next.Bots, next.AlwaysOn, optInIDs(next.HostedOptIns))
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionBotChannelPolicyChanged, channelSubject(channelID), detail, now); err != nil {
			return err
		}
		// The channel's notice of the change (issue #3189), beside its
		// audit row.
		if err := insertPolicyNoticeTx(ctx, tx, channelID, next.Bots, next.AlwaysOn, now); err != nil {
			return err
		}
		out.Bots, err = channelBotsTx(ctx, tx, channelID)
		return err
	})
	if err != nil {
		return ChannelBotPolicyWrite{}, err
	}
	return out, nil
}

// channelBotPolicyChanges names the fields of a policy that differ, in a
// fixed order.
func channelBotPolicyChanges(prev, next schema.ChannelBotPolicyV1) []string {
	var out []string
	if prev.Bots != next.Bots {
		out = append(out, "bots")
	}
	if prev.AlwaysOn != next.AlwaysOn {
		out = append(out, "always_on")
	}
	if !slices.Equal(prev.HostedOptIns, next.HostedOptIns) {
		out = append(out, "hosted_opt_ins")
	}
	return out
}

func optInIDs(optIns []schema.BotHostedOptInV1) string {
	if len(optIns) == 0 {
		return "none"
	}
	ids := make([]string, len(optIns))
	for i, o := range optIns {
		ids[i] = strconv.FormatInt(o.BotID, 10)
	}
	return strings.Join(ids, ",")
}

// channelBotsTx lists the profiled bots that are live members of channelID.
func channelBotsTx(ctx context.Context, tx execer, channelID int64) ([]int64, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT b.principal_id FROM bot_profiles b JOIN `+liveMembers+` c ON c.principal_id = b.principal_id
		 WHERE c.channel_id = ? ORDER BY b.principal_id`, channelID)
	if err != nil {
		return nil, fmt.Errorf("store: list bots of channel %d: %w", channelID, err)
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return nil, fmt.Errorf("store: list bots of channel %d: %w", channelID, err)
	}
	return ids, nil
}

// ChannelBots lists the profiled bots that are live members of channelID: the
// sockets a change to the channel's gate inputs drops.
func (s *Store) ChannelBots(ctx context.Context, channelID int64) ([]int64, error) {
	return channelBotsTx(ctx, s.db, channelID)
}

// AnyBotProfiles reports whether any principal has a bot profile. A change
// that can affect only profiled bots' frames (an edit) skips the bot gate
// generation when none does.
func (s *Store) AnyBotProfiles(ctx context.Context) (bool, error) {
	var any bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM bot_profiles)").Scan(&any); err != nil {
		return false, fmt.Errorf("store: any bot profiles: %w", err)
	}
	return any, nil
}

// voidBotOptInsTx deletes every hosted opt-in of botID (design §2.5: a
// provider_id change voids them), auditing each channel's and writing a
// bot_opt_in_voided notice in it (issue #3189), and returns the channels.
func voidBotOptInsTx(ctx context.Context, tx execer, actor string, botID int64, now time.Time) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT channel_id FROM channel_bot_opt_ins WHERE bot_id = ? ORDER BY channel_id", botID)
	if err != nil {
		return nil, fmt.Errorf("store: read opt-ins of bot %d: %w", botID, err)
	}
	channels, err := scanIDs(rows)
	if err != nil {
		return nil, fmt.Errorf("store: read opt-ins of bot %d: %w", botID, err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM channel_bot_opt_ins WHERE bot_id = ?", botID); err != nil {
		return nil, fmt.Errorf("store: void opt-ins of bot %d: %w", botID, err)
	}
	for _, ch := range channels {
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionBotChannelPolicyChanged, channelSubject(ch),
			fmt.Sprintf("fields=hosted_opt_ins voided=%d reason=provider_id_changed", botID), now); err != nil {
			return nil, err
		}
		if err := insertBotNoticeTx(ctx, tx, ch, schema.ChannelNoticeBotOptInVoided, botID, 0, now); err != nil {
			return nil, err
		}
	}
	return channels, nil
}

// memberEpochTx is principalID's membership epoch in channelID, and whether it
// is a live member now. A membership from before migration 79 has epoch 0.
func memberEpochTx(ctx context.Context, tx execer, channelID, principalID int64) (epoch int64, member bool, err error) {
	if member, err = isChannelMemberTx(ctx, tx, channelID, principalID); err != nil || !member {
		return 0, false, err
	}
	switch err := tx.QueryRowContext(ctx,
		"SELECT epoch FROM channel_member_epochs WHERE channel_id = ? AND principal_id = ?", channelID, principalID).Scan(&epoch); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, true, nil
	case err != nil:
		return 0, false, fmt.Errorf("store: read membership epoch: %w", err)
	}
	return epoch, true, nil
}

// BotMembershipEpoch is botID's membership epoch in channelID, read when its
// socket is admitted. Every cursor write the socket makes is conditional on
// it; ErrNotChannelMember when the bot is not a live member.
func (s *Store) BotMembershipEpoch(ctx context.Context, botID, channelID int64) (int64, error) {
	epoch, member, err := memberEpochTx(ctx, s.db, channelID, botID)
	if err != nil {
		return 0, err
	}
	if !member {
		return 0, ErrNotChannelMember
	}
	return epoch, nil
}

// BotCursorStart is the floor of a bot's new socket on channelID (design
// §2.4): the stored cursor when one exists for this membership, or else the
// committed tail, stored as the cursor (the bootstrap). The caller registers
// its hub subscription first, so every row above the answer is either
// buffered or covered by the first sweep. Both are conditional on epoch still
// being the bot's membership (ErrBotCursorStale), so a socket of an old
// membership cannot recreate the cursor a removal deleted.
func (s *Store) BotCursorStart(ctx context.Context, botID, channelID, epoch int64, now time.Time) (cursor int64, bootstrapped bool, err error) {
	err = s.withImmediateTx(ctx, func(tx execer) error {
		cursor, bootstrapped = 0, false
		current, member, err := memberEpochTx(ctx, tx, channelID, botID)
		if err != nil {
			return err
		}
		if !member || current != epoch {
			return ErrBotCursorStale
		}
		var stored int64
		var storedEpoch int64
		switch err := tx.QueryRowContext(ctx,
			"SELECT cursor, epoch FROM bot_cursors WHERE bot_id = ? AND channel_id = ?", botID, channelID).Scan(&stored, &storedEpoch); {
		case err == nil && storedEpoch == epoch:
			cursor = stored
			return nil
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("store: read bot cursor: %w", err)
		}
		tail, err := historyWatermarkTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO bot_cursors (bot_id, channel_id, epoch, cursor, updated_at) VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT (bot_id, channel_id) DO UPDATE SET epoch = excluded.epoch, cursor = excluded.cursor, updated_at = excluded.updated_at`,
			botID, channelID, epoch, tail, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: bootstrap bot cursor: %w", err)
		}
		cursor, bootstrapped = tail, true
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return cursor, bootstrapped, nil
}

// AdvanceBotCursor moves botID's cursor on channelID up to to, after a sweep
// has written every gated row at or below it (design §2.4). It never moves a
// cursor down. It is conditional on epoch still being the bot's membership,
// and the cursor's (ErrBotCursorStale).
func (s *Store) AdvanceBotCursor(ctx context.Context, botID, channelID, epoch, to int64, now time.Time) error {
	return s.withImmediateTx(ctx, func(tx execer) error {
		current, member, err := memberEpochTx(ctx, tx, channelID, botID)
		if err != nil {
			return err
		}
		if !member || current != epoch {
			return ErrBotCursorStale
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE bot_cursors SET cursor = MAX(cursor, ?), updated_at = ? WHERE bot_id = ? AND channel_id = ? AND epoch = ?`,
			to, now.UnixMilli(), botID, channelID, epoch)
		if err != nil {
			return fmt.Errorf("store: advance bot cursor: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("store: advance bot cursor: %w", err)
		} else if n != 1 {
			return ErrBotCursorStale
		}
		return nil
	})
}

// deleteBotCursorTx removes principalID's cursor on channelID, in the
// membership-removal transaction (design §2.4): a re-add bootstraps fresh at
// the tail. An earlier migration that removes members (40) runs before
// migration 79 made the table, and there is no cursor to delete then.
func deleteBotCursorTx(ctx context.Context, tx execer, channelID, principalID int64) error {
	switch exists, err := tableExistsTx(ctx, tx, "bot_cursors"); {
	case err != nil:
		return err
	case !exists:
		return nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM bot_cursors WHERE bot_id = ? AND channel_id = ?", principalID, channelID); err != nil {
		return fmt.Errorf("store: delete bot cursor: %w", err)
	}
	return nil
}

// botStandingTx is the part of the frame gate that concerns the bot and the
// channel, not one message (design §2.2(2)): the bot is profiled and enabled,
// an enabled principal, a live member of channelID, self-hosted (hosted
// delivery is closed until SB10), granted messages.read with read there by
// its manifest within its sponsor's ceiling, as at every other use
// (agentManifestWithinCeilingTx, issue #3417); the channel is not archived
// and its policy admits the bot. Membership is asked before anything a bot
// can be told about the channel or itself there, so a bot that is not in the
// channel is answered as for one that does not exist. It returns the profile,
// the bot's current name (the mention rule's) and the channel's policy.
func botStandingTx(ctx context.Context, tx execer, botID, channelID int64) (schema.BotProfileV1, string, schema.ChannelBotPolicyV1, error) {
	var none schema.ChannelBotPolicyV1
	profile, err := botProfileTx(ctx, tx, botID)
	switch {
	case errors.Is(err, ErrNotFound):
		return schema.BotProfileV1{}, "", none, ErrBotUnbound
	case err != nil:
		return schema.BotProfileV1{}, "", none, err
	}
	if !profile.Enabled {
		return schema.BotProfileV1{}, "", none, ErrBotDisabled
	}
	var name string
	var disabledAt sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT name, disabled_at FROM principals WHERE id = ?", botID).Scan(&name, &disabledAt); err != nil {
		return schema.BotProfileV1{}, "", none, fmt.Errorf("store: read bot principal %d: %w", botID, err)
	}
	if disabledAt.Valid {
		return schema.BotProfileV1{}, "", none, ErrBotDisabled
	}
	member, err := isChannelMemberTx(ctx, tx, channelID, botID)
	if err != nil {
		return schema.BotProfileV1{}, "", none, err
	}
	if !member {
		return schema.BotProfileV1{}, "", none, ErrNotChannelMember
	}
	// Hosted delivery is closed in conchd until SB10 (design §2.5): the
	// locality alone refuses, whatever the channel opted in to.
	if profile.ProviderLocality == schema.BotLocalityHosted {
		return schema.BotProfileV1{}, "", none, ErrBotHostedUnavailable
	}
	switch m, err := agentManifestWithinCeilingTx(ctx, tx, botID); {
	case errors.Is(err, ErrNotFound):
		return schema.BotProfileV1{}, "", none, ErrBotNoReadGrant
	case err != nil:
		return schema.BotProfileV1{}, "", none, err
	case !manifestReadsChannel(m, channelID):
		return schema.BotProfileV1{}, "", none, botReadRefusalTx(ctx, tx, botID, channelID)
	}
	var archived sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT archived_at FROM channels WHERE id = ?", channelID).Scan(&archived); err != nil {
		return schema.BotProfileV1{}, "", none, fmt.Errorf("store: read channel %d: %w", channelID, err)
	}
	if archived.Valid {
		return schema.BotProfileV1{}, "", none, ErrBotNotInvoked
	}
	policy, err := channelBotPolicyTx(ctx, tx, channelID)
	if err != nil {
		return schema.BotProfileV1{}, "", none, err
	}
	switch policy.Bots {
	case schema.ChannelBotsOff:
		return schema.BotProfileV1{}, "", none, ErrBotPolicyOff
	case schema.ChannelBotsSelfHostedOnly, schema.ChannelBotsAny:
		// A self-hosted bot needs no opt-in; a hosted one never got here.
	default:
		return schema.BotProfileV1{}, "", none, ErrBotPolicyOff
	}
	return profile, name, policy, nil
}

// manifestReadsChannel reports whether m grants messages.read with read in
// channelID.
func manifestReadsChannel(m schema.AgentManifestV1, channelID int64) bool {
	return m.Allows(schema.CapabilityMessagesRead) && m.AllowsChannel(channelID, schema.ChannelPermissionRead)
}

// botReadRefusalTx is why botID may not read channelID, once the manifest
// within the ceiling was found not to let it: ErrBotReadSuspended when the
// stored manifest grants the read, else ErrBotNoReadGrant. It never allows.
func botReadRefusalTx(ctx context.Context, tx execer, botID, channelID int64) error {
	stored, err := agentManifestTx(ctx, tx, botID)
	if err != nil {
		return err
	}
	if manifestReadsChannel(stored, channelID) {
		return ErrBotReadSuspended
	}
	return ErrBotNoReadGrant
}

// BotStanding is botStandingTx on its own, for a bot socket's admission
// (design §2.4): nil, or the refusal that turns the bot away from channelID.
func (s *Store) BotStanding(ctx context.Context, botID, channelID int64) error {
	return s.withReadTx(ctx, func(tx execer) error {
		_, _, _, err := botStandingTx(ctx, tx, botID, channelID)
		return err
	})
}

// HostedOptInHolds reports whether policy holds botID with providerID, its
// current provider (design §2.5): the condition SB10 opens hosted delivery
// under. It is unused by the gate until then; it is here, with the opt-in
// storage and its reset, so SB10 has only to call it.
func HostedOptInHolds(policy schema.ChannelBotPolicyV1, botID int64, providerID string) bool {
	return slices.ContainsFunc(policy.HostedOptIns, func(o schema.BotHostedOptInV1) bool {
		return o.BotID == botID && o.ProviderID == providerID
	})
}
