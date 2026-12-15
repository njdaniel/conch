package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/njdaniel/conch/pkg/schema"
)

// Notification preferences (issue #1713, Mobile M11-A;
// docs/design/mobile-notifications.md §6.1).
//
// One row per credential, which is one sign-in: a phone on "mentions" and a
// desk on "all" are two credentials. No row means
// schema.DefaultNotificationPreferences(). The row belongs to the credential
// and ends with it: every site that revokes a credential calls
// endCredentialNotificationsTx in the same transaction
// (TestEveryCredentialRevocationEndsItsNotifications keeps it so), and the
// session sweep deletes the rows of credentials that expired or went idle,
// which are not revocations and so have no site of their own.
//
// This file keeps the preferences. The feed they shape is read in audience.go,
// which is the only code that reads message rows.

// GetNotificationPreferences returns the preferences of credentialID as
// stored, or the defaults when it has written none. Muted is never nil.
func (s *Store) GetNotificationPreferences(ctx context.Context, credentialID int64) (schema.NotificationPreferencesV1, error) {
	return notificationPreferencesOf(ctx, s.db, credentialID)
}

func notificationPreferencesOf(ctx context.Context, q execer, credentialID int64) (schema.NotificationPreferencesV1, error) {
	var policy, muted string
	var preview, quiet int
	err := q.QueryRowContext(ctx,
		`SELECT policy, preview, quiet_when_unreachable, muted FROM notification_preferences WHERE credential_id = ?`,
		credentialID).Scan(&policy, &preview, &quiet, &muted)
	if errors.Is(err, sql.ErrNoRows) {
		return schema.DefaultNotificationPreferences(), nil
	}
	if err != nil {
		return schema.NotificationPreferencesV1{}, fmt.Errorf("store: read notification preferences of credential %d: %w", credentialID, err)
	}
	prefs := schema.NotificationPreferencesV1{
		Policy:               schema.NotificationPolicy(policy),
		Muted:                []int64{},
		Preview:              preview == 1,
		QuietWhenUnreachable: quiet == 1,
	}
	if err := json.Unmarshal([]byte(muted), &prefs.Muted); err != nil || prefs.Muted == nil {
		return schema.NotificationPreferencesV1{}, fmt.Errorf("store: read notification preferences of credential %d: unreadable muted list", credentialID)
	}
	return prefs, nil
}

// NormalizeNotificationPreferences returns prefs as the store keeps them:
// muted deduplicated, ascending, and never nil. pkg/schema has no normaliser
// of its own for these (its Validate refuses a bad list and says the server
// stores a repeated id once), so the rule is written here, once, for the
// stored form and the answer alike. The caller has validated prefs.
func NormalizeNotificationPreferences(prefs schema.NotificationPreferencesV1) schema.NotificationPreferencesV1 {
	muted := slices.Clone(prefs.Muted)
	slices.Sort(muted)
	prefs.Muted = slices.Compact(muted)
	if prefs.Muted == nil {
		prefs.Muted = []int64{}
	}
	return prefs
}

// PutNotificationPreferences replaces the whole preference object of
// credentialID and returns it as stored: normalised. It validates first, so a
// value that schema refuses is never written, and writes only for a
// credential that is live: a request that raced a revocation finds none and
// gets ErrNotFound, rather than leaving a row nothing will ever delete. The
// muted ids are not checked against membership (§5.5).
func (s *Store) PutNotificationPreferences(ctx context.Context, credentialID int64, prefs schema.NotificationPreferencesV1, now time.Time) (schema.NotificationPreferencesV1, error) {
	if err := prefs.Validate(); err != nil {
		return schema.NotificationPreferencesV1{}, err
	}
	prefs = NormalizeNotificationPreferences(prefs)
	muted, err := json.Marshal(prefs.Muted)
	if err != nil {
		return schema.NotificationPreferencesV1{}, fmt.Errorf("store: write notification preferences of credential %d: %w", credentialID, err)
	}
	err = s.withImmediateTx(ctx, func(tx execer) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO notification_preferences (credential_id, policy, preview, quiet_when_unreachable, muted, updated_at)
			 SELECT c.id, ?, ?, ?, ?, ? FROM credentials c WHERE c.id = ? AND c.revoked_at IS NULL
			 ON CONFLICT (credential_id) DO UPDATE SET
			     policy = excluded.policy, preview = excluded.preview,
			     quiet_when_unreachable = excluded.quiet_when_unreachable,
			     muted = excluded.muted, updated_at = excluded.updated_at`,
			string(prefs.Policy), boolInt(prefs.Preview), boolInt(prefs.QuietWhenUnreachable), string(muted), now.UnixMilli(), credentialID)
		if err != nil {
			return fmt.Errorf("store: write notification preferences of credential %d: %w", credentialID, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("store: write notification preferences of credential %d: %w", credentialID, err)
		} else if n != 1 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return schema.NotificationPreferencesV1{}, err
	}
	return prefs, nil
}

// endCredentialNotificationsTx ends everything a credential holds for phone
// notifications, in the caller's transaction: it deletes the notification
// preferences of credentialID (issue #1713) and ends its active push
// registrations with reason credential_revoked, clearing their targets and
// writing one push_registration_ended row each as actor (issue #1714). It is
// called, next to endCredentialSessionsTx, by every site that sets
// credentials.revoked_at, so there is no moment at which the credential is dead
// and its preferences or its registrations are not. If the revocation is
// refused and the transaction rolls back, everything stays. It is the one
// helper for both, so the structural guard over it holds for the registrations
// too.
func endCredentialNotificationsTx(ctx context.Context, tx execer, actor string, credentialID int64, now time.Time) error {
	// An older migration's Go step (the community migration, 40) ends guest
	// visits through the revocation helpers, before the tables exist. There
	// is then nothing to end: no row can predate its table.
	prefs, err := tableExistsTx(ctx, tx, "notification_preferences")
	if err != nil {
		return fmt.Errorf("store: remove notification preferences of credential %d: %w", credentialID, err)
	}
	if prefs {
		if _, err := tx.ExecContext(ctx, "DELETE FROM notification_preferences WHERE credential_id = ?", credentialID); err != nil {
			return fmt.Errorf("store: remove notification preferences of credential %d: %w", credentialID, err)
		}
	}
	// The channel settings (issue #1831) are the preferences' too.
	if err := endCredentialChannelNotificationsTx(ctx, tx, credentialID); err != nil {
		return err
	}
	push, err := tableExistsTx(ctx, tx, "push_registrations")
	if err != nil {
		return fmt.Errorf("store: end push registrations of credential %d: %w", credentialID, err)
	}
	if push {
		return endCredentialPushTx(ctx, tx, actor, credentialID, now)
	}
	return nil
}

// tableExistsTx reports whether the database has a table called name.
func tableExistsTx(ctx context.Context, tx execer, name string) (bool, error) {
	var exists int
	switch err := tx.QueryRowContext(ctx,
		"SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?", name).Scan(&exists); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// sweepNotificationPreferencesTx deletes the preferences of credentials that
// are no longer usable though nothing revoked them: expired, idle past
// their bound, or generation-dead (its auth_generation is not its principal's
// now, as after InvalidateRestored, which bumps every principal without
// setting revoked_at; resolve.go refuses such a credential),
// and nothing else would ever remove its row.
func sweepNotificationPreferencesTx(ctx context.Context, tx execer, now time.Time) error {
	// The channel settings (issue #1831) go with the preferences, by the
	// same rule.
	for _, table := range []string{"notification_preferences", "channel_notification_settings"} {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM `+table+` WHERE credential_id IN (
			     SELECT id FROM credentials
			     WHERE (expires_at IS NOT NULL AND expires_at <= ?1)
			        OR (idle_ms IS NOT NULL AND COALESCE(last_used_at, created_at) + idle_ms <= ?1)
			        OR auth_generation <> (SELECT p.auth_generation FROM principals p WHERE p.id = credentials.principal_id))`,
			now.UnixMilli()); err != nil { // #nosec G202 -- the table is one of two constants
			return fmt.Errorf("store: sweep notification preferences: %w", err)
		}
	}
	return nil
}

// notificationText is the text a summary carries under preview (§6.3): runs
// of whitespace become one space, the ends are trimmed, and a body longer
// than schema.MaxNotificationTextChars characters is cut to its first
// MaxNotificationTextChars-1 and an ellipsis, which is the browser's snippet.
// Whitespace is JavaScript's \s, as schema.Mentions has it, so the two
// clients cut the same text.
func notificationText(body string) string {
	text := strings.Join(strings.FieldsFunc(body, isJSSpace), " ")
	if utf8.RuneCountInString(text) <= schema.MaxNotificationTextChars {
		return text
	}
	runes := []rune(text)
	return string(runes[:schema.MaxNotificationTextChars-1]) + "…"
}

// isJSSpace reports whether r is a JavaScript \s code point.
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// PendingNotificationPosition is the internal position signed by the server
// for the v2 feed. At an equal timestamp channel messages sort before DMs.
// ConversationID is zero for a channel, whose message IDs are global.
//
// A missed call (issue #2240) is at its ended_at in its conversation, after
// every DM of that conversation at the same time: its MessageID is
// math.MaxInt64 and CallID is the attempt id, which orders calls among
// themselves. CallID is empty for a message. Positions are ordered by
// (At, ConversationID, MessageID, CallID), which is Less.
type PendingNotificationPosition struct {
	At, ConversationID, MessageID int64
	CallID                        string
}

// Less reports whether p is before q in the feed's order.
func (p PendingNotificationPosition) Less(q PendingNotificationPosition) bool {
	if p.At != q.At {
		return p.At < q.At
	}
	if p.ConversationID != q.ConversationID {
		return p.ConversationID < q.ConversationID
	}
	if p.MessageID != q.MessageID {
		return p.MessageID < q.MessageID
	}
	return p.CallID < q.CallID
}

// missedCallPosition is the feed position of a missed call.
func missedCallPosition(endedAt, conversationID int64, callID string) PendingNotificationPosition {
	return PendingNotificationPosition{At: endedAt, ConversationID: conversationID, MessageID: math.MaxInt64, CallID: callID}
}

type pendingDirect struct {
	position PendingNotificationPosition
	author   int64
	body     string
	spoiler  bool
}

type pendingMissedCall struct {
	position PendingNotificationPosition
	revision int64
	caller   int64
	// hasMessage: the conversation holds a message, so its peer is named
	// to the reader as the DM list names them (dmFillPeerTx's Revision > 0).
	hasMessage bool
}

// ListPendingNotificationsV2 merges the same channel candidates as v1 with
// unread DMs and the reader's missed calls. Access, credential liveness,
// preferences and summaries come from one read snapshot. Act-as credentials
// retain the channel-only feed.
func (s *Store) ListPendingNotificationsV2(ctx context.Context, reader Reader, credentialID int64, after PendingNotificationPosition, now time.Time) (page schema.ListPendingNotificationsResponseV2, position PendingNotificationPosition, err error) {
	page.Summaries = []schema.NotificationSummaryV2{}
	position = after
	if !reader.Scoped || reader.PrincipalID <= 0 {
		return page, position, errors.New("store: pending feed requires a scoped principal")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return page, position, err
	}
	defer func() { _ = tx.Rollback() }()
	var name string
	var own bool
	err = tx.QueryRowContext(ctx, `SELECT p.name, (`+dmSelfMadeCond+`)
		FROM credentials c JOIN principals p ON p.id = c.principal_id
		WHERE c.id = ? AND p.id = ? AND p.kind = 'human' AND p.disabled_at IS NULL
		AND `+liveCredentialWhere(now), credentialID, reader.PrincipalID).Scan(&name, &own) // #nosec G202 -- constant predicates and the server clock
	if errors.Is(err, sql.ErrNoRows) {
		return page, position, ErrCredentialNotFound
	}
	if err != nil {
		return page, position, err
	}
	prefs, err := notificationPreferencesOf(ctx, tx, credentialID)
	if err != nil {
		return page, position, err
	}
	settings, err := allChannelNotificationsOf(ctx, tx, credentialID)
	if err != nil || !mayAlertAnyChannel(prefs, settings) {
		return page, position, err
	}
	const limit = PendingNotificationScanBound + 1
	channel, err := pendingChannelCandidates(ctx, tx, reader, 0, &after, limit)
	if err != nil {
		return page, position, err
	}
	var direct []pendingDirect
	var calls []pendingMissedCall
	// A DM has no channel settings: the global policy alone decides, and
	// off admits none (issue #1831 leaves DMs as they were). A missed call
	// is the DMs' kind of notice and follows the same rule (issue #2240).
	if own && prefs.Policy != schema.NotificationPolicyOff {
		direct, err = pendingDMCandidates(ctx, tx, reader.PrincipalID, after, limit)
		if err != nil {
			return page, position, err
		}
		calls, err = pendingMissedCallCandidates(ctx, tx, reader.PrincipalID, after, now, limit)
		if err != nil {
			return page, position, err
		}
	}
	alerts := newPendingAlertRule(prefs, settings)
	blocked, err := blockedSetOf(ctx, tx, reader.PrincipalID)
	if err != nil {
		return page, position, err
	}

	var kept []pendingCandidate
	channelAt := func(c pendingCandidate) PendingNotificationPosition {
		return PendingNotificationPosition{At: c.summary.PostedAt.Time().UnixMilli(), MessageID: c.summary.MessageID}
	}
	for examined := 0; examined < PendingNotificationScanBound && len(page.Summaries)+len(page.MissedCalls) < schema.MaxPendingNotificationsPage && (len(channel) != 0 || len(direct) != 0 || len(calls) != 0); examined++ {
		// Take the earliest head of the three, in Less's order.
		var next PendingNotificationPosition
		source := ""
		if len(channel) != 0 {
			next, source = channelAt(channel[0]), "channel"
		}
		if len(direct) != 0 && (source == "" || direct[0].position.Less(next)) {
			next, source = direct[0].position, "direct"
		}
		if len(calls) != 0 && (source == "" || calls[0].position.Less(next)) {
			source = "call"
		}
		switch source {
		case "call":
			c := calls[0]
			calls = calls[1:]
			position = c.position
			entry, err := pendingMissedCallEntry(ctx, tx, reader.PrincipalID, c)
			if err != nil {
				return page, position, err
			}
			page.MissedCalls = append(page.MissedCalls, entry)
			continue
		case "direct":
			c := direct[0]
			direct = direct[1:]
			position = c.position
			summary, err := pendingDirectSummary(ctx, tx, reader.PrincipalID, c, prefs.Preview)
			if err != nil {
				return page, position, err
			}
			page.Summaries = append(page.Summaries, summary)
			continue
		}
		c := channel[0]
		channel = channel[1:]
		position = channelAt(c)
		admitted, err := qualifyPendingChannel(ctx, tx, &c, prefs, alerts, blocked, name)
		if err != nil {
			return page, position, err
		}
		if admitted {
			kept = append(kept, c)
			page.Summaries = append(page.Summaries, schema.NotificationSummaryV2{
				Schema:    schema.NotificationSummarySchemaV2,
				Context:   schema.MessageContext{Kind: schema.MessageContextChannel, ChannelID: c.summary.ChannelID, ChannelName: c.summary.ChannelName},
				MessageID: c.summary.MessageID, PostedAt: c.summary.PostedAt, Kind: c.summary.Kind,
				AuthorID: c.summary.AuthorID, AuthorName: c.summary.AuthorName, Text: c.summary.Text,
			})
		}
	}
	page.More = len(channel) != 0 || len(direct) != 0 || len(calls) != 0
	names, err := pendingChannelNames(ctx, tx, reader, kept)
	if err != nil {
		return page, position, err
	}
	for i := range page.Summaries {
		summary := &page.Summaries[i]
		if summary.Context.Kind == schema.MessageContextChannel && summary.AuthorName == "" {
			summary.AuthorName = names[[2]int64{summary.Context.ChannelID, summary.AuthorID}]
		}
	}
	return page, position, nil
}

func pendingDirectSummary(ctx context.Context, q execer, viewer int64, c pendingDirect, preview bool) (schema.NotificationSummaryV2, error) {
	summary := schema.NotificationSummaryV2{
		Schema:    schema.NotificationSummarySchemaV2,
		Context:   schema.MessageContext{Kind: schema.MessageContextDirect, ConversationID: c.position.ConversationID},
		MessageID: c.position.MessageID, PostedAt: schema.NewTimestamp(time.UnixMilli(c.position.At)),
		Kind: schema.NotificationKindDirect, AuthorID: c.author,
	}
	peer := DMConversation{ID: c.position.ConversationID, PeerID: c.author, Revision: 1}
	if err := dmFillPeerTx(ctx, q, viewer, &peer); err != nil {
		return summary, err
	}
	summary.AuthorName = peer.PeerName
	if preview && !c.spoiler && !strings.Contains(c.body, "||") {
		summary.Text = notificationText(c.body)
	}
	return summary, nil
}

// pendingMissedCallEntry names the caller as the conversation names its peer
// to the reader: a conversation with no message names them only to who may
// know them (dmFillPeerTx). The pair check is the candidate query's
// (pendingMissedCallCandidates), so every candidate is an entry.
func pendingMissedCallEntry(ctx context.Context, q execer, viewer int64, c pendingMissedCall) (entry schema.MissedCallNotificationV1, err error) {
	entry = schema.MissedCallNotificationV1{
		Schema: schema.MissedCallNotificationSchemaV1, CallID: c.position.CallID, Revision: c.revision,
		ConversationID: c.position.ConversationID, CallerID: c.caller,
		MissedAt: schema.NewTimestamp(time.UnixMilli(c.position.At)),
	}
	peer := DMConversation{ID: c.position.ConversationID, PeerID: c.caller}
	if c.hasMessage {
		peer.Revision = 1
	}
	if err := dmFillPeerTx(ctx, q, viewer, &peer); err != nil {
		return entry, err
	}
	entry.CallerName = peer.PeerName
	return entry, nil
}
