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

// standingGrantNotices is standingNotices for a manager grant on an existing
// member (issue #3208): the kinds of standing that announce one. A grant
// made on standing records no via of its own (manages_ordinary 0), so it is
// written as operator_standing; a break-glass grant has no entry, as for a
// membership.
var standingGrantNotices = map[schema.ChannelMembershipVia]standingNotice{
	schema.ChannelMembershipViaOperatorStanding: {
		kind:   schema.AccountNoticeKindOperatorGrantedManagesByStanding,
		action: schema.AuditActionChannelManagesGrantedByOperatorStanding,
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
	return writeStandingNoticeTx(ctx, tx, actor, standingNotices, standing, channelID, memberID, actorID, func() (int64, bool, error) {
		return foreignIssuerTx(ctx, tx, actorID)
	}, now)
}

// noticeAddByStandingTx is noticeMembershipByStandingTx for the add routes
// (issue #3220): an own add (ownAddTx: the actor adds themselves, or the
// issuer of the credential they act with) is announced in a channel public
// only on standing (visibility_ordinary 0) as in a private one, matching
// operatorJoinConfirmationTx. An add of someone else is announced in a
// private channel alone, as before.
func noticeAddByStandingTx(ctx context.Context, tx execer, actor string, standing schema.ChannelMembershipVia, channelID, memberID, actorID int64, now time.Time) error {
	if standing.Ordinary() || actorID == 0 {
		return nil
	}
	own, err := ownAddTx(ctx, tx, memberID, actorID)
	if err != nil {
		return err
	}
	return writeStandingNoticeOnTx(ctx, tx, actor, standingNotices, standing, channelID, memberID, actorID, func() (int64, bool, error) {
		return foreignIssuerTx(ctx, tx, actorID)
	}, own, now)
}

// noticeManagesGrantByStandingTx announces and audits, in the transaction
// that just made memberID, already a member of channelID, one of its
// managers, a grant made on standing (issue #3208; ADR-014 B6-G): ordinary
// says whether the grant was made by the channel's own rules
// (callerOrdinaryManagerTx), actorID who made it and actor its audit actor.
// It is noticeMembershipByStandingTx's rule and writer with the grant's
// notice (operator_granted_manages_by_standing) and audit action
// (channel_manages_granted_by_operator_standing): nothing for an ordinary
// grant, no principal or a public channel; otherwise a notice to every
// enabled manager other than the actor and the member granted, or with none
// to the owners, naming the issuer of an act-as credential. Callers call it
// only for a grant that changed something; a revoke is not announced.
func noticeManagesGrantByStandingTx(ctx context.Context, tx execer, actor string, ordinary bool, channelID, memberID, actorID int64, now time.Time) error {
	if ordinary {
		return nil
	}
	return writeStandingNoticeTx(ctx, tx, actor, standingGrantNotices, schema.ChannelMembershipViaOperatorStanding, channelID, memberID, actorID,
		func() (int64, bool, error) { return foreignIssuerTx(ctx, tx, actorID) }, now)
}

// noticeLandingByStandingTx announces and audits, in the transaction of a
// redemption or a guest admission, a landing of memberID in channelID
// through invite inviteID that landingViaTx judged as standing (via): the
// rest of ADR-014 B6-G, issue #3208. It is noticeMembershipByStandingTx's
// rule and writer, with the standing taken from the link rather than from
// the request: the landing is the link's, so its actor is the invite's
// maker (by_name, and principal:<maker> on the audit row), and its issuer is
// the principal whose credential made the link (invites.credential_issuer),
// named when that is not the maker. A credential recorded as not the
// maker's with no issuer on record (0) is foreign with issuer 0, as for an
// add; an invite from before migration 79 (NULL) recorded none, so it names
// no issuer.
//
// It writes nothing for an ordinary via, for no invite (0: open sign-up's
// default channels and the open guest address, made by no principal, as for
// an add with actorID 0), for an invite that is not on record, for a link
// made on its maker's own credential by a maker who holds no operator
// standing at the landing (makerHeldStandingTx), and nothing in a public
// channel. A link made with someone else's credential is announced whatever
// its maker holds: the issuer's standing may be what it rests on. The landing of the channel's own manager's
// link is ordinary (invite), so it is not announced. The notice is
// operator_joined_by_standing, the same as an add's: "<maker> added <member>
// to #<channel>" is what the landing did.
func noticeLandingByStandingTx(ctx context.Context, tx execer, via schema.ChannelMembershipVia, channelID, memberID, inviteID int64, now time.Time) error {
	if via.Ordinary() || inviteID == 0 {
		return nil
	}
	var maker, issuer sql.NullInt64
	switch err := tx.QueryRowContext(ctx, "SELECT created_by, credential_issuer FROM invites WHERE id = ?", inviteID).Scan(&maker, &issuer); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("store: standing notice: read invite %d: %w", inviteID, err)
	}
	if !maker.Valid || maker.Int64 == 0 {
		return nil
	}
	foreign := issuer.Valid && issuer.Int64 != maker.Int64
	if !foreign {
		held, err := makerHeldStandingTx(ctx, tx, channelID, maker.Int64)
		if err != nil || !held {
			return err
		}
	}
	return writeStandingNoticeTx(ctx, tx, principalActor(maker.Int64), standingNotices, via, channelID, memberID, maker.Int64, func() (int64, bool, error) {
		if !foreign {
			return 0, false, nil
		}
		return issuer.Int64, true, nil
	}, now)
}

// selfJoinUsedStandingTx reports whether joinerID's self-join of channelID
// rests on someone's standing (issue #3220), judged before the write as
// noticeLandingByStandingTx judges a link's maker: the request's credential
// was issued by someone other than the joiner (foreignIssuerTx; the issuer's
// standing may be what it rests on), or the joiner holds operator standing
// there (makerHeldStandingTx). A plain member's join of a channel made
// public on standing is recorded operator_standing as well, since the
// channel admitted it only on standing, but nobody's standing was used by
// the join, so it is neither confirmed nor announced: the visibility change
// that made it possible is audited where it was made.
func selfJoinUsedStandingTx(ctx context.Context, tx execer, channelID, joinerID int64) (bool, error) {
	_, foreign, err := foreignIssuerTx(ctx, tx, joinerID)
	if err != nil || foreign {
		return foreign, err
	}
	return makerHeldStandingTx(ctx, tx, channelID, joinerID)
}

// noticeSelfJoinByStandingTx announces and audits, in the transaction that
// just wrote joinerID's self-join of channelID, a join recorded on standing
// (via) by a joiner selfJoinUsedStandingTx found using it (issue #3220):
// noticeMembershipByStandingTx's notice and audit action, with the joiner as
// actor and member, in a private channel (never reached: a self-join needs
// a public one) or in one public only on standing (visibility_ordinary 0).
// A channel public by its own rules is announced as it was before: never,
// since anyone may join it.
func noticeSelfJoinByStandingTx(ctx context.Context, tx execer, via schema.ChannelMembershipVia, channelID, joinerID int64, now time.Time) error {
	return writeStandingNoticeOnTx(ctx, tx, principalActor(joinerID), standingNotices, via, channelID, joinerID, joinerID, func() (int64, bool, error) {
		return foreignIssuerTx(ctx, tx, joinerID)
	}, true, now)
}

// makerHeldStandingTx reports whether makerID, the maker of a link landing
// someone in channelID, holds operator standing there at the landing: it
// holds manage_channels now (judged as a redemption judges the maker,
// makerRightsTx with standing true), or it is a manager of the channel
// appointed on standing (manages_ordinary 0). The channel's own ordinary
// manager holds no standing there: a landing on their link, one from before
// migration 79 included, is not announced. A plain member holds neither: a legacy
// invite they made before #1134 used to land its joiner in the private
// channels they are in, which landingViaTx records as operator_standing, but
// nobody's operator standing was used, so the landing is not announced as
// such. Since issue #3213 such a landing no longer happens: redemption drops
// a private channel the maker does not manage (legacyLandingTx).
func makerHeldStandingTx(ctx context.Context, tx execer, channelID, makerID int64) (bool, error) {
	rights, err := makerRightsTx(ctx, tx, makerID, true)
	if err != nil {
		return false, fmt.Errorf("store: standing notice: %w", err)
	}
	if rights.channels {
		return true, nil
	}
	var manages bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM `+liveMembers+` m WHERE m.channel_id = ? AND m.principal_id = ? AND `+managesSQL("m")+` AND m.manages_ordinary = 0)`,
		channelID, makerID).Scan(&manages); err != nil {
		return false, fmt.Errorf("store: standing notice: check maker %d manages channel %d: %w", makerID, channelID, err)
	}
	return manages, nil
}

// writeStandingNoticeTx is the one writer behind noticeMembershipByStandingTx,
// noticeLandingByStandingTx and noticeManagesGrantByStandingTx: their rule,
// for a write made by actorID on standing, with table saying which notice
// and audit action each kind of standing sends (standingNotices for a
// membership, standingGrantNotices for a manager grant) and issuerOf
// whether the credential the write rests on was issued by someone other
// than actorID, and who (0 when not on record). issuerOf is asked only once
// the write is to be announced.
func writeStandingNoticeTx(ctx context.Context, tx execer, actor string, table map[schema.ChannelMembershipVia]standingNotice,
	standing schema.ChannelMembershipVia, channelID, memberID, actorID int64,
	issuerOf func() (issuer int64, foreign bool, err error), now time.Time) error {
	return writeStandingNoticeOnTx(ctx, tx, actor, table, standing, channelID, memberID, actorID, issuerOf, false, now)
}

// writeStandingNoticeOnTx is writeStandingNoticeTx with publicOnStanding
// saying whether a channel public only on standing (visibility_ordinary 0)
// is announced as a private one is: true for an own join on standing (issue
// #3220: a self-join, or an own add through the add routes); false for every
// other write, which is announced in a private channel alone.
func writeStandingNoticeOnTx(ctx context.Context, tx execer, actor string, table map[schema.ChannelMembershipVia]standingNotice,
	standing schema.ChannelMembershipVia, channelID, memberID, actorID int64,
	issuerOf func() (issuer int64, foreign bool, err error), publicOnStanding bool, now time.Time) error {
	if standing.Ordinary() || actorID == 0 {
		return nil
	}
	var visibility string
	var ordinaryVisibility bool
	if err := tx.QueryRowContext(ctx, "SELECT visibility, visibility_ordinary FROM channels WHERE id = ?", channelID).Scan(&visibility, &ordinaryVisibility); err != nil {
		return fmt.Errorf("store: standing notice: read channel %d: %w", channelID, err)
	}
	switch {
	case visibility == string(schema.ChannelPrivate):
	case visibility == string(schema.ChannelPublic) && publicOnStanding && !ordinaryVisibility:
	default:
		return nil
	}
	n, ok := table[standing]
	if !ok {
		return fmt.Errorf("store: standing notice: no notice for a membership via %q", standing)
	}
	issuer, foreign, err := issuerOf()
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
		 WHERE m.channel_id = ? AND `+managesSQL("m")+` AND m.principal_id NOT IN (?, ?)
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
// a no-op success. For a kept sign-in notice and a passkey notice (added or
// removed), the dismissal and its audit event commit together, and a kept
// credential needs a standing proof, so a stolen sign-in cannot clear the
// trace of what it did without leaving one (issue #3084).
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
		audited := auditedNoticeDismissal(kind)
		if audited {
			if _, err := requireKeptRecentAuthTx(ctx, tx, principalID, credentialID, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE account_notices SET dismissed_at = ? WHERE id = ? AND principal_id = ?",
			now.UnixMilli(), id, principalID); err != nil {
			return fmt.Errorf("store: dismiss account notice: %w", err)
		}
		if audited {
			return appendAuditEventTx(ctx, tx, principalActor(principalID), AuditAccountNoticeDismissed,
				fmt.Sprintf("account_notice:%d", id), "kind="+string(kind), now)
		}
		return nil
	})
}

// auditedNoticeDismissal reports whether dismissing a notice of kind is
// proof-gated for a kept sign-in and audited: the kept sign-in notice and
// the passkey notices.
func auditedNoticeDismissal(kind schema.AccountNoticeKind) bool {
	switch kind {
	case schema.AccountNoticeKindOperatorSignInKept, schema.AccountNoticeKindPasskeyAdded, schema.AccountNoticeKindPasskeyRemoved:
		return true
	}
	return false
}
