package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Account notices (issue #2042, child of #2013; Nick's decision B of
// 2026-11-19): what the server tells a member about their own account. The
// first kind says a password was set or reset through an enrolment or
// reset link another principal made. act_as_members lets an operator make
// such a link, and whoever opens it chooses the password; the audit log
// records the use, and the member is told here, on a sign-in of their own
// (the server decides that; see provenance.go).
//
// A notice belongs to one principal. Every read and every dismissal names
// that principal and no other, so one member's notices are never visible to
// anyone else and carry only the name of whoever made the link.

// AuditAccountNoticeDismissed records dismissal of a kept sign-in notice.
const AuditAccountNoticeDismissed = "account_notice_dismissed"

// noticePasswordSetByLinkTx records, in the transaction that stores the
// password, that principalID's password was set through a link made by
// makerID. A link the person made themselves (makerID is theirs) or one with
// no maker (0) writes nothing: nobody else was involved.
func noticePasswordSetByLinkTx(ctx context.Context, tx execer, principalID, makerID int64, now time.Time) error {
	if makerID == 0 || makerID == principalID {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO account_notices (principal_id, kind, by_name, at)
		 VALUES (?, ?, COALESCE((SELECT name FROM principals WHERE id = ?), ''), ?)`,
		principalID, string(schema.AccountNoticeKindPasswordSetByLink), makerID, now.UnixMilli()); err != nil {
		return fmt.Errorf("store: record account notice: %w", err)
	}
	return nil
}

// Operator standing in private channels (Permissions V2 B6c, issue #3158;
// ADR-014 amendment of 2026-12-19, B6-G; design 03 §3.7, gap G07; 04 §2.3).
// manage_channels lets an operator, an owner or a granted agent write any
// membership of any private channel (ADR-013 decision 3). The right stays;
// it becomes visible. The rule is keyed on the standing the write used, as
// membershipViaTx decides it (via), not on the role or on who is added: a
// self-add, an add of someone else, an owner's add and an add through the
// AI-admin door are all announced when their via is not ordinary.
//
// Owners are announced too (the issue's recommendation, adopted): an owner
// who is not an ordinary manager of the channel writes the membership on
// standing like an operator, and the rule is about standing, not role.

// standingNotice is what a membership written on one kind of standing
// sends: the account notice its recipients get and the audit action that
// records it.
type standingNotice struct {
	kind   schema.AccountNoticeKind
	action string
}

// standingNotices lists the kinds of standing that announce a membership.
// A single community writes operator_standing alone. Multi mode's
// break-glass read (ADR-024, P4) adds its entry here and reuses
// noticeMembershipByStandingTx unchanged; until then a break-glass via is
// refused rather than written unannounced.
var standingNotices = map[schema.ChannelMembershipVia]standingNotice{
	schema.ChannelMembershipViaOperatorStanding: {
		kind:   schema.AccountNoticeKindOperatorJoinedByStanding,
		action: schema.AuditActionChannelJoinedByOperatorStanding,
	},
}

// noticeMembershipByStandingTx announces and audits, in the transaction that
// just wrote memberID's membership of channelID, a membership written on
// standing: standing is the via the write recorded, actorID the principal
// who made it and actor its audit actor. It writes nothing when standing is
// ordinary, when no principal made the write (actorID 0: authentication
// off, the host, a system path; nobody used anyone's standing), or when the
// channel is public, which anyone may join.
//
// Otherwise it writes one notice to every enabled manager of the channel
// other than the actor and the person added (who can manage only by this
// very write), or, when there is none, to every enabled owner other than the
// actor; and one audit row under the standing's action. Both name the issuer
// of the credential the request authenticated with when another principal
// issued it (act-as). A standing with no entry in standingNotices is an
// error, so the add is rolled back rather than written unannounced.
//
// The notice names the channel, the actor, the person added and the issuer,
// each of whom its recipients can already see: a manager sees the channel
// and its members, and an owner sees everything.
func noticeMembershipByStandingTx(ctx context.Context, tx execer, actor string, standing schema.ChannelMembershipVia, channelID, memberID, actorID int64, now time.Time) error {
	if standing.Ordinary() || actorID == 0 {
		return nil
	}
	var visibility string
	if err := tx.QueryRowContext(ctx, "SELECT visibility FROM channels WHERE id = ?", channelID).Scan(&visibility); err != nil {
		return fmt.Errorf("store: standing notice: read channel %d: %w", channelID, err)
	}
	if visibility != string(schema.ChannelPrivate) {
		return nil
	}
	n, ok := standingNotices[standing]
	if !ok {
		return fmt.Errorf("store: standing notice: no notice for a membership via %q", standing)
	}
	issuer, foreign, err := foreignIssuerTx(ctx, tx, actorID)
	if err != nil {
		return err
	}
	if !foreign {
		issuer = 0 // the actor's own credential, or none: no issuer to name
	}
	recipients, err := standingNoticeRecipientsTx(ctx, tx, channelID, memberID, actorID)
	if err != nil {
		return err
	}
	for _, id := range recipients {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO account_notices (principal_id, kind, by_name, at, channel_name, member_name, issuer_name)
			 VALUES (?, ?,
			   COALESCE((SELECT name FROM principals WHERE id = ?), ''), ?,
			   COALESCE((SELECT name FROM channels WHERE id = ?), ''),
			   COALESCE((SELECT name FROM principals WHERE id = ?), ''),
			   COALESCE((SELECT name FROM principals WHERE id = ?), ''))`,
			id, string(n.kind), actorID, now.UnixMilli(), channelID, memberID, issuer); err != nil {
			return fmt.Errorf("store: record standing notice: %w", err)
		}
	}
	detail := fmt.Sprintf("principal=%d standing=%s", memberID, standing)
	if foreign {
		detail += fmt.Sprintf(" issuer=%d", issuer)
	}
	return appendAuditEventTx(ctx, tx, actor, n.action, channelSubject(channelID), detail, now)
}

// standingNoticeRecipientsTx is who noticeMembershipByStandingTx tells: the
// enabled managers of channelID (people, not guests, unbanned) other than
// actorID and memberID; and when there are none, the enabled owners other
// than actorID. It may be empty: an owner adding on standing to a channel
// with no manager, with no other owner, tells nobody, and the audit row is
// the record.
func standingNoticeRecipientsTx(ctx context.Context, tx execer, channelID, memberID, actorID int64) ([]int64, error) {
	managers, err := principalIDsTx(ctx, tx,
		`SELECT m.principal_id FROM `+liveMembers+` m JOIN principals p ON p.id = m.principal_id
		 WHERE m.channel_id = ? AND m.manages = 1 AND m.principal_id NOT IN (?, ?)
		   AND p.kind = 'human' AND p.disabled_at IS NULL AND p.hidden_at IS NULL AND NOT `+activeGuestSQL+`
		 ORDER BY m.principal_id`, channelID, actorID, memberID)
	if err != nil || len(managers) > 0 {
		return managers, err
	}
	return principalIDsTx(ctx, tx,
		`SELECT p.id FROM principals p
		 WHERE p.role = 'operator' AND p.owner = 1 AND p.kind = 'human' AND p.disabled_at IS NULL AND p.hidden_at IS NULL
		   AND p.id <> ?
		 ORDER BY p.id`, actorID)
}

// principalIDsTx runs query and returns the ids it selects.
func principalIDsTx(ctx context.Context, tx execer, query string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: standing notice recipients: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: standing notice recipients: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: standing notice recipients: %w", err)
	}
	return ids, nil
}

// standingNoticeMigration adds the names a channel membership notice
// carries (issue #3158): empty on every row before it, and on every other
// kind.
var standingNoticeMigration = []string{
	`ALTER TABLE account_notices ADD COLUMN channel_name TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE account_notices ADD COLUMN member_name TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE account_notices ADD COLUMN issuer_name TEXT NOT NULL DEFAULT ''`,
}

func noticeSelfServiceResetTx(ctx context.Context, tx execer, principalID int64, kind schema.AccountNoticeKind, now time.Time) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO account_notices (principal_id, kind, by_name, at) VALUES (?, ?, ?, ?)`,
		principalID, kind, schema.AccountNoticeMakerSelfService, now.UnixMilli()); err != nil {
		return fmt.Errorf("store: record self-service reset notice: %w", err)
	}
	return nil
}

// ListAccountNotices returns principalID's notices they have not dismissed,
// newest first. It reads no other principal's. The result is never nil.
func (s *Store) ListAccountNotices(ctx context.Context, principalID int64) ([]schema.AccountNoticeV1, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, kind, by_name, at, device_name, channel_name, member_name, issuer_name, agent_name FROM account_notices
		 WHERE principal_id = ? AND dismissed_at IS NULL ORDER BY at DESC, id DESC`, principalID)
	if err != nil {
		return nil, fmt.Errorf("store: list account notices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []schema.AccountNoticeV1{}
	for rows.Next() {
		var (
			n  schema.AccountNoticeV1
			at int64
		)
		var kind string
		if err := rows.Scan(&n.ID, &kind, &n.ByName, &at, &n.DeviceName, &n.ChannelName, &n.MemberName, &n.IssuerName, &n.AgentName); err != nil {
			return nil, fmt.Errorf("store: list account notices: scan: %w", err)
		}
		n.Kind, n.At = schema.AccountNoticeKind(kind), schema.NewTimestamp(time.UnixMilli(at))
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list account notices: %w", err)
	}
	return out, nil
}

// DismissAccountNotice dismisses notice id for principalID, who must own it:
// another's id, and an id never issued, are ErrNotFound and write nothing,
// so the answer says nothing of whether it exists. One already dismissed is
// a no-op success. For a kept sign-in notice, the dismissal and its audit
// event commit together, and a kept credential needs a standing proof.
func (s *Store) DismissAccountNotice(ctx context.Context, principalID, credentialID, id int64, now time.Time) error {
	return s.withImmediateTx(ctx, func(tx execer) error {
		var kind schema.AccountNoticeKind
		var dismissed bool
		switch err := tx.QueryRowContext(ctx,
			"SELECT kind, dismissed_at IS NOT NULL FROM account_notices WHERE id = ? AND principal_id = ?", id, principalID).
			Scan(&kind, &dismissed); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("store: read account notice for dismissal: %w", err)
		case dismissed:
			return nil
		}
		if kind == schema.AccountNoticeKindOperatorSignInKept {
			if _, err := requireKeptRecentAuthTx(ctx, tx, principalID, credentialID, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE account_notices SET dismissed_at = ? WHERE id = ? AND principal_id = ?",
			now.UnixMilli(), id, principalID); err != nil {
			return fmt.Errorf("store: dismiss account notice: %w", err)
		}
		if kind == schema.AccountNoticeKindOperatorSignInKept {
			return appendAuditEventTx(ctx, tx, principalActor(principalID), AuditAccountNoticeDismissed,
				fmt.Sprintf("account_notice:%d", id), "kind="+string(kind), now)
		}
		return nil
	})
}
