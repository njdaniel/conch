package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Channel notices (issue #3189, SB3a of epic #2915;
// docs/design/server-chatbots.md §2.5): the lines the server writes in a
// channel when what its bots receive changes. Each is written in the
// transaction that makes the change, beside that change's audit row, so a
// change that rolls back leaves none:
//
//   - bot_joined: by the channel_members_bot_joined trigger, for every
//     membership insert of a profiled bot, whichever path makes it; and by
//     PutBotProfile, in each channel an agent is already in when a profile
//     is first attached to it;
//   - bot_disclosure_changed: by PutBotProfile, in each channel of the bot,
//     when its disclosure_version moves;
//   - bot_policy_changed: by PutChannelBotPolicy, when the policy changed;
//   - bot_opt_in_voided: by voidBotOptInsTx, in each channel whose hosted
//     opt-in a provider_id change voided.
//
// A notice is not a message: it has no author, and nothing reads it as one
// (the frame gate, the context route, search, unread counts and
// notifications read the messages table only). It is never updated or
// deleted; triggers refuse both.

// channelNoticesMigration is migration 80.
var channelNoticesMigration = []string{
	// The kind-specific columns follow the kind, as ChannelNoticeV1.Validate
	// says: a bot and its name for the bot kinds, a disclosure version for
	// a join and a disclosure change, the policy for a policy change.
	// bot_name is the bot's name when the notice was written, so a later
	// rename does not rewrite it.
	`CREATE TABLE channel_notices (
	id                 INTEGER PRIMARY KEY,
	channel_id         INTEGER NOT NULL REFERENCES channels (id),
	kind               TEXT    NOT NULL CHECK (kind IN ('bot_joined', 'bot_disclosure_changed', 'bot_policy_changed', 'bot_opt_in_voided')),
	bot_id             INTEGER REFERENCES principals (id),
	bot_name           TEXT,
	disclosure_version INTEGER CHECK (disclosure_version IS NULL OR disclosure_version >= 1),
	bots               TEXT    CHECK (bots IS NULL OR bots IN ('off', 'self_hosted_only', 'any')),
	always_on          INTEGER CHECK (always_on IS NULL OR always_on IN (0, 1)),
	created_at         INTEGER NOT NULL,
	CHECK ((kind = 'bot_policy_changed') = (bot_id IS NULL)),
	CHECK ((bot_id IS NULL) = (bot_name IS NULL)),
	CHECK ((kind = 'bot_policy_changed') = (bots IS NOT NULL AND always_on IS NOT NULL)),
	CHECK ((kind = 'bot_policy_changed') OR (bots IS NULL AND always_on IS NULL)),
	CHECK ((kind IN ('bot_joined', 'bot_disclosure_changed')) = (disclosure_version IS NOT NULL))
)`,
	`CREATE INDEX channel_notices_by_channel ON channel_notices (channel_id, id)`,
	`CREATE TRIGGER channel_notices_no_update BEFORE UPDATE ON channel_notices
BEGIN SELECT RAISE(ABORT, 'a channel notice never changes'); END`,
	`CREATE TRIGGER channel_notices_no_delete BEFORE DELETE ON channel_notices
BEGIN SELECT RAISE(ABORT, 'a channel notice is never deleted'); END`,
	// A profiled bot's join, by any path that inserts a membership (the
	// add routes, an invite, a self-join, a default channel), in that
	// insert's transaction. An agent with no profile writes nothing here;
	// PutBotProfile writes its join notices when a profile is attached.
	`CREATE TRIGGER channel_members_bot_joined AFTER INSERT ON channel_members
WHEN EXISTS (SELECT 1 FROM bot_profiles WHERE principal_id = NEW.principal_id)
BEGIN
	INSERT INTO channel_notices (channel_id, kind, bot_id, bot_name, disclosure_version, created_at)
	SELECT NEW.channel_id, 'bot_joined', p.id, p.name, b.disclosure_version, NEW.created_at
	FROM principals p JOIN bot_profiles b ON b.principal_id = p.id
	WHERE p.id = NEW.principal_id;
END`,
}

// insertBotNoticeTx writes a notice of kind about botID in channelID. A
// disclosureVersion of 0 stores none (bot_opt_in_voided).
func insertBotNoticeTx(ctx context.Context, tx execer, channelID int64, kind schema.ChannelNoticeKind, botID, disclosureVersion int64, now time.Time) error {
	var version any
	if disclosureVersion > 0 {
		version = disclosureVersion
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO channel_notices (channel_id, kind, bot_id, bot_name, disclosure_version, created_at)
		 SELECT ?, ?, id, name, ?, ? FROM principals WHERE id = ?`,
		channelID, string(kind), version, now.UnixMilli(), botID)
	if err != nil {
		return fmt.Errorf("store: write %s notice in channel %d: %w", kind, channelID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: write %s notice in channel %d: %w", kind, channelID, err)
	}
	if n != 1 {
		return fmt.Errorf("store: write %s notice in channel %d: bot %d not found", kind, channelID, botID)
	}
	return nil
}

// insertPolicyNoticeTx writes a bot_policy_changed notice in channelID
// stating the policy now.
func insertPolicyNoticeTx(ctx context.Context, tx execer, channelID int64, bots schema.ChannelBotsPolicy, alwaysOn bool, now time.Time) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO channel_notices (channel_id, kind, bots, always_on, created_at) VALUES (?, ?, ?, ?, ?)`,
		channelID, string(schema.ChannelNoticeBotPolicyChanged), string(bots), boolInt(alwaysOn), now.UnixMilli()); err != nil {
		return fmt.Errorf("store: write policy notice in channel %d: %w", channelID, err)
	}
	return nil
}

// principalChannelsTx lists the channels principalID is a live member of.
func principalChannelsTx(ctx context.Context, tx execer, principalID int64) ([]int64, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT c.channel_id FROM `+liveMembers+` c WHERE c.principal_id = ? ORDER BY c.channel_id`, principalID)
	if err != nil {
		return nil, fmt.Errorf("store: list channels of principal %d: %w", principalID, err)
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return nil, fmt.Errorf("store: list channels of principal %d: %w", principalID, err)
	}
	return ids, nil
}

// channelNoticeColumns are the columns scanChannelNotice reads, of a
// statement that names channel_notices n.
const channelNoticeColumns = `n.id, n.channel_id, n.kind, n.bot_id, n.bot_name, n.disclosure_version, n.bots, n.always_on, n.created_at`

func scanChannelNotice(scan func(dest ...any) error) (schema.ChannelNoticeV1, error) {
	var (
		n         schema.ChannelNoticeV1
		kind      string
		botID     sql.NullInt64
		botName   sql.NullString
		version   sql.NullInt64
		bots      sql.NullString
		alwaysOn  sql.NullInt64
		createdAt int64
	)
	if err := scan(&n.ID, &n.ChannelID, &kind, &botID, &botName, &version, &bots, &alwaysOn, &createdAt); err != nil {
		return schema.ChannelNoticeV1{}, err
	}
	n.Schema = schema.ChannelNoticeSchemaV1
	n.Kind = schema.ChannelNoticeKind(kind)
	n.CreatedAt = schema.NewTimestamp(time.UnixMilli(createdAt))
	n.BotID = botID.Int64
	n.DisclosureVersion = version.Int64
	n.Bots = schema.ChannelBotsPolicy(bots.String)
	if alwaysOn.Valid {
		on := alwaysOn.Int64 == 1
		n.AlwaysOn = &on
	}
	n.Body = ChannelNoticeBody(n.Kind, botName.String, n.Bots, n.AlwaysOn != nil && *n.AlwaysOn)
	// A stored notice is served only if it is valid (fail closed).
	if err := n.Validate(); err != nil {
		return schema.ChannelNoticeV1{}, fmt.Errorf("store: channel notice %d is invalid: %w", n.ID, err)
	}
	return n, nil
}

// ChannelNoticeBody is the text a notice is shown with: one fixed sentence
// for its kind, naming the bot by the name it had when the notice was
// written. It is plain text; a client renders it as text.
func ChannelNoticeBody(kind schema.ChannelNoticeKind, botName string, bots schema.ChannelBotsPolicy, alwaysOn bool) string {
	switch kind {
	case schema.ChannelNoticeBotJoined:
		return botName + " joined this channel as a server bot. Messages that invoke it are sent to its model provider: its card says where."
	case schema.ChannelNoticeBotDisclosureChanged:
		return botName + " changed what it discloses: its card shows the new details."
	case schema.ChannelNoticeBotOptInVoided:
		return "The hosted opt-in for " + botName + " was voided because its provider changed. A channel manager can opt in again."
	case schema.ChannelNoticeBotPolicyChanged:
		admits := map[schema.ChannelBotsPolicy]string{
			schema.ChannelBotsOff:            "no bots",
			schema.ChannelBotsSelfHostedOnly: "self-hosted bots only",
			schema.ChannelBotsAny:            "any bot",
		}[bots]
		listening := "off"
		if alwaysOn {
			listening = "on"
		}
		return "The channel's bot policy changed: " + admits + ", always-on listening " + listening + "."
	}
	return "The channel changed."
}

// ChannelNoticesPage is one page of ListChannelNotices.
type ChannelNoticesPage struct {
	Notices []schema.ChannelNoticeV1
	// NextAfter is the id to pass as after for the next page, or 0 when
	// the page was not full.
	NextAfter int64
}

// ListChannelNotices returns up to limit notices of channelID with id
// greater than after, oldest first, that reader may see. A reader is a live
// member of the channel; a member held to a history bound (a guest, or a
// readmitted member, issue #719) sees only the notices written since its
// membership began. Reader.PrincipalID 0 (authentication off) sees them all:
// whether a reader may use the channel at all is the handler's gate, as for
// messages. A non-member reader gets an empty page.
func (s *Store) ListChannelNotices(ctx context.Context, channelID int64, reader Reader, after int64, limit int) (ChannelNoticesPage, error) {
	if limit <= 0 || limit > schema.MaxChannelNoticesPage {
		limit = schema.MaxChannelNoticesPage
	}
	var (
		rows *sql.Rows
		err  error
	)
	if reader.PrincipalID == 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT `+channelNoticeColumns+` FROM channel_notices n
			 WHERE n.channel_id = ? AND n.id > ? ORDER BY n.id LIMIT ?`, channelID, after, limit)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT `+channelNoticeColumns+` FROM channel_notices n
			 JOIN `+liveMembers+` m ON m.channel_id = n.channel_id AND m.principal_id = ?
			 JOIN principals p ON p.id = m.principal_id AND p.disabled_at IS NULL
			 WHERE n.channel_id = ? AND n.id > ?
			   AND ((m.history_after IS NULL
			         AND NOT EXISTS (SELECT 1 FROM guest_visits v WHERE v.principal_id = m.principal_id AND v.state = 'active'))
			        OR n.created_at >= m.created_at)
			 ORDER BY n.id LIMIT ?`, reader.PrincipalID, channelID, after, limit)
	}
	if err != nil {
		return ChannelNoticesPage{}, fmt.Errorf("store: list notices of channel %d: %w", channelID, err)
	}
	defer func() { _ = rows.Close() }()
	page := ChannelNoticesPage{Notices: []schema.ChannelNoticeV1{}}
	for rows.Next() {
		n, err := scanChannelNotice(rows.Scan)
		if err != nil {
			return ChannelNoticesPage{}, fmt.Errorf("store: list notices of channel %d: %w", channelID, err)
		}
		page.Notices = append(page.Notices, n)
	}
	if err := rows.Err(); err != nil {
		return ChannelNoticesPage{}, fmt.Errorf("store: list notices of channel %d: %w", channelID, err)
	}
	if len(page.Notices) == limit {
		page.NextAfter = page.Notices[len(page.Notices)-1].ID
	}
	return page, nil
}

// LatestChannelNoticeID is the id of channelID's newest notice, or 0 when it
// has none: where a socket opened now starts sending them from.
func (s *Store) LatestChannelNoticeID(ctx context.Context, channelID int64) (int64, error) {
	var id sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT MAX(id) FROM channel_notices WHERE channel_id = ?", channelID).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("store: latest notice of channel %d: %w", channelID, err)
	}
	return id.Int64, nil
}
