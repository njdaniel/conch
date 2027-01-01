package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Who issued each credential and hook (issue #1024, ADR-014 O13,
// docs/design/admin-roles.md §7.5, §12 A12). credentials.issued_by and
// hooks.issued_by name the principal that issued the row: the operator who
// created or rotated the credential or bound the hook, or the person
// themself for a sign-in. NULL where no principal did (a bootstrap, a link
// or invite redemption, whose actors are not principals) or where none is on
// record (rows from before e48b6e3, 2026-10-08, backfilled from the audit
// trail by migration 42). What a non-owner issued to someone other than
// itself stays live when its act_as_members goes, when it is demoted and
// when it is disabled (§7.5): each of those answers with the list
// (IssuedToOthers, IssuedToOthersBy), and the owner revokes it all in one
// step (RevokeIssued).
//
// "What a person issued" is more than the rows whose issued_by names them: a
// credential or hook made with a credential of theirs is theirs too, at any
// number of steps (credential_chain.go, issue #3415), or a colleague's
// credential they made and then rotated with itself would outlive them. A
// credential redeemed from a sign-in link has no issued_by; its issuer is the
// link's maker, read from the link's row (issue #3434). So a device link's,
// which its person made, is their own, unless somebody else's credential
// stands behind it.
//
// Sign-in links nobody has used yet are not listed (IssuedKind has no value
// for them), but are never left open: a disable, a demotion and the sweep
// each close those the person made or stands behind (openSignInLinksTx).
//
// Neither are open invites, and the same three close them (issue #3556,
// invite_credentials.go). Whoever joined through one stays:
// POST /v1/principals/{id}/disable-invitees ends those.

// issuedByMigration is the schema version that adds the two columns.
const issuedByMigration = 42

// AuditIssuedRevokedAll records an owner's revoke-all of what a principal
// issued to others: actor the owner, subject the issuer, detail the counts.
const AuditIssuedRevokedAll = "issued_revoked_all"

// issuedDetail reads the credential or hook a credential_created,
// credential_rotated or hook_created audit row names: its detail starts
// "credential=<id>" or "hook=<id>" (credentialDetail, hookDetail).
var issuedDetail = regexp.MustCompile(`^(credential|hook)=([0-9]+)\b`)

// issuerOf is the principal behind an audit actor ("principal:<id>"), or 0
// for any other actor (system, a link, an invite): what issued_by records.
func issuerOf(actor string) int64 {
	id, ok := principalOfActor(actor)
	if !ok {
		return 0
	}
	return id
}

// principalOfActor reads the id of an audit actor or subject of the form
// "principal:<id>", positive.
func principalOfActor(s string) (int64, bool) {
	rest, ok := strings.CutPrefix(s, "principal:")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	return id, err == nil && id > 0
}

// backfillIssuedBy is migration 42's Go step: it fills issued_by from the
// audit trail. For each credential or hook, the latest credential_created,
// credential_rotated or hook_created row naming its id whose actor is a
// principal decides (a credential rotated by someone other than its maker
// is a new row, named by the rotation; the latest row wins should two name
// one id). A row with no such audit row, as every one from before e48b6e3,
// stays NULL, and so does one whose actor names no principal on record.
func backfillIssuedBy(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT actor, detail FROM audit_events
		 WHERE action IN ('credential_created', 'credential_rotated', 'hook_created')
		   AND actor LIKE 'principal:%'
		 ORDER BY id`)
	if err != nil {
		return fmt.Errorf("backfill issued_by: read audit rows: %w", err)
	}
	issuers := map[schema.IssuedKind]map[int64]int64{schema.IssuedCredential: {}, schema.IssuedHook: {}}
	for rows.Next() {
		var actor, detail string
		if err := rows.Scan(&actor, &detail); err != nil {
			_ = rows.Close()
			return fmt.Errorf("backfill issued_by: scan audit row: %w", err)
		}
		from, ok := principalOfActor(actor)
		m := issuedDetail.FindStringSubmatch(detail)
		if !ok || m == nil {
			continue
		}
		id, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			continue
		}
		// Later rows overwrite earlier ones: the latest issuer wins.
		issuers[schema.IssuedKind(m[1])][id] = from
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("backfill issued_by: read audit rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("backfill issued_by: read audit rows: %w", err)
	}
	// Only a principal on record is written: principals are never deleted,
	// but the column references them and the trail is not trusted to agree.
	for kind, stmt := range map[schema.IssuedKind]string{
		schema.IssuedCredential: `UPDATE credentials SET issued_by = ? WHERE id = ? AND EXISTS (SELECT 1 FROM principals WHERE id = ?)`,
		schema.IssuedHook:       `UPDATE hooks SET issued_by = ? WHERE id = ? AND EXISTS (SELECT 1 FROM principals WHERE id = ?)`,
	} {
		for id, from := range issuers[kind] {
			if _, err := tx.ExecContext(ctx, stmt, from, id, from); err != nil {
				return fmt.Errorf("backfill issued_by: %s %d: %w", kind, id, err)
			}
		}
	}
	return nil
}

// IssuedToOthers lists the live credentials and hooks that someone other
// than an owner issued to a principal other than itself (ADR-014 design
// §7.5, O13): what the answer to a PUT that turns act_as_members off for
// operators lists, so that the owner can revoke them. Taking the permission
// away ends none of them.
//
// Issued covers the whole chain (issue #3415): the row's issued_by
// (migration 42), or the maker of the sign-in link the credential was
// redeemed from (issue #3434), and everyone who stands behind the credential
// it was made with (made_with, migration 93). An item for which neither is on
// record is absent, and so is one whose chain does not add up, unless a maker
// it does record counts. What only owners stand behind is left out: owners keep
// act_as_members. An item is live while it is not revoked and, for a
// credential, not expired at now. Oldest first, a credential before a hook
// issued in the same millisecond, then by id.
//
// IssuedBy names the operator an item is listed for: the one issued_by
// (or the link) records where that is one, else the nearest behind it. So an
// item is never said to be issued by its own holder.
func (s *Store) IssuedToOthers(ctx context.Context, now time.Time) ([]schema.IssuedByOperatorV1, error) {
	return s.issuedToOthers(ctx, 0, now)
}

// IssuedToOthersBy is IssuedToOthers for one issuer: what principal issuer
// issued to others that is still live, each with issuer as its IssuedBy.
// Empty for an owner, whose issues are never listed, and for an unknown id.
func (s *Store) IssuedToOthersBy(ctx context.Context, issuer int64, now time.Time) ([]schema.IssuedByOperatorV1, error) {
	if issuer <= 0 {
		return []schema.IssuedByOperatorV1{}, nil
	}
	return s.issuedToOthers(ctx, issuer, now)
}

func (s *Store) issuedToOthers(ctx context.Context, issuer int64, now time.Time) ([]schema.IssuedByOperatorV1, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("store: issued to others: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return issuedToOthersTx(ctx, tx, issuer, now)
}

// holderNotOwnerSQL is the holder test of issuedRowsTx. An owner is an
// operator with the mark (Principal.IsOwner), fixed, not a permission. A
// credential or hook held by an owner is never listed and never revoked by
// the sweep (security review of #1024, NB-1). Owners' credentials end
// deliberately, one by one or through their own revoke-all, never as a side
// effect of cleaning up after someone else: an ex-owner X may have issued one
// to owner O, and the sweep of X must not sign O out.
const holderNotOwnerSQL = "NOT (p.role = 'operator' AND p.owner = 1)"

// issuedToOthersTx is IssuedToOthers inside tx; issuer 0 is every issuer.
func issuedToOthersTx(ctx context.Context, tx execer, issuer int64, now time.Time) ([]schema.IssuedByOperatorV1, error) {
	rows, err := issuedRowsTx(ctx, tx, issuer, sql.NullInt64{Int64: now.UnixMilli(), Valid: true})
	if err != nil {
		return nil, fmt.Errorf("store: issued to others: %w", err)
	}
	out := make([]schema.IssuedByOperatorV1, 0, len(rows))
	for _, r := range rows {
		out = append(out, schema.IssuedByOperatorV1{Kind: r.kind, ID: r.id, PrincipalID: r.holder, IssuedBy: r.by,
			IssuedAt: schema.NewTimestamp(time.UnixMilli(r.createdAt))})
	}
	return out, nil
}

// issuedRow is a credential or hook somebody issued to another.
type issuedRow struct {
	kind                  schema.IssuedKind
	id, holder, createdAt int64
	// by is the operator the row is here for (issuerInRowTx).
	by        int64
	channelID int64 // a hook's channel; 0 for a credential
	label     string
	// issuedBy is the row's issued_by or, for a credential redeemed from a
	// sign-in link, the link's maker; madeWith is the row's column.
	issuedBy, madeWith sql.NullInt64
}

// issuedRowsTx reads the unrevoked credentials and hooks issuer issued to a
// principal other than itself, or, for issuer 0, that anyone but an owner did.
// Those of an owner issuer are none. Both the list (issuedToOthersTx) and the
// sweep (RevokeIssued) read this, so what is listed and what is revoked cannot
// diverge. liveAt, when set, leaves out credentials expired by then: the sweep
// does not set it. Oldest first.
func issuedRowsTx(ctx context.Context, tx execer, issuer int64, liveAt sql.NullInt64) ([]issuedRow, error) {
	owners, seen := map[int64]bool{}, chainSteps{}
	mayCount := func(id int64) (bool, error) {
		if issuer != 0 && id != issuer {
			return false, nil
		}
		owner, known := owners[id]
		if !known {
			var err error
			if owner, err = ownerMarkTx(ctx, tx, id); err != nil {
				return false, err
			}
			owners[id] = owner
		}
		return !owner, nil
	}
	// A row somebody else's credential stands behind is read whoever issued
	// it, and its chain walked below; the others are matched here. A
	// credential from a sign-in link stores no issued_by: the link's maker is
	// its issuer, as in the walk (credentialStepSQL). A link gives at most one
	// credential, and a credential comes from at most one link. The + keeps
	// SQLite from finding each link by its person, which costs the square of
	// one person's sign-ins; it indexes the used links by credential for this
	// query instead.
	const issued = `(x.made_with > 0 OR (x.issued_by <> x.principal_id AND (? = 0 OR x.issued_by = ?)))`
	rows, err := tx.QueryContext(ctx,
		`SELECT 'credential' AS kind, x.id AS id, x.principal_id, x.issued_by, x.made_with, x.created_at AS created_at, 0, x.label
		   FROM (SELECT c.id, c.principal_id, COALESCE(c.issued_by, l.created_by) AS issued_by,
		                c.made_with, c.created_at, c.expires_at, c.label
		           FROM credentials c
		           LEFT JOIN sign_in_links l ON l.credential_id = c.id AND +l.principal_id = c.principal_id
		          WHERE c.revoked_at IS NULL) x JOIN principals p ON p.id = x.principal_id
		  WHERE (? IS NULL OR x.expires_at IS NULL OR x.expires_at > ?)
		    AND `+holderNotOwnerSQL+` AND `+issued+`
		 UNION ALL
		 SELECT 'hook', x.id, x.principal_id, x.issued_by, x.made_with, x.created_at, x.channel_id, x.label
		   FROM hooks x JOIN principals p ON p.id = x.principal_id
		  WHERE x.revoked_at IS NULL AND `+holderNotOwnerSQL+` AND `+issued+`
		 ORDER BY created_at, kind, id`,
		liveAt, liveAt, issuer, issuer, issuer, issuer)
	if err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	var read []issuedRow
	for rows.Next() {
		var r issuedRow
		if err := rows.Scan(&r.kind, &r.id, &r.holder, &r.issuedBy, &r.madeWith, &r.createdAt, &r.channelID, &r.label); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan: %w", err)
		}
		read = append(read, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("read rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	out := read[:0]
	for _, r := range read {
		if r.by, err = issuerInRowTx(ctx, tx, seen, r, mayCount); err != nil {
			return nil, err
		}
		if r.by != 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

// issuerInRowTx returns the nearest principal behind r, other than its
// holder, for whom counts holds, 0 for none. The chain is walked only when
// the row's own issuer is not that one and somebody else's credential stands
// behind it. Makers the walk found before a chain stopped adding up count:
// they are on record, and leaving a row out for the rest would keep it live.
func issuerInRowTx(ctx context.Context, tx execer, seen chainSteps, r issuedRow, counts func(id int64) (bool, error)) (int64, error) {
	if r.issuedBy.Valid && r.issuedBy.Int64 != r.holder {
		if ok, err := counts(r.issuedBy.Int64); err != nil {
			return 0, err
		} else if ok {
			return r.issuedBy.Int64, nil
		}
	}
	if r.madeWith.Int64 == madeWithNone {
		return 0, nil
	}
	read := func() (credentialMakers, error) { return credentialMakersSeenTx(ctx, tx, seen, r.id, r.holder) }
	if r.kind == schema.IssuedHook {
		read = func() (credentialMakers, error) { return hookMakersTx(ctx, tx, seen, r.id) }
	}
	makers, err := read()
	if err != nil {
		return 0, err
	}
	for _, id := range makers.ids {
		if ok, err := counts(id); err != nil {
			return 0, err
		} else if ok {
			return id, nil
		}
	}
	return 0, nil
}

// RevokedIssued is what RevokeIssued did: the counts the wire answer
// carries, the sign-in links and invites closed, which only the audit rows
// say, and the revoked credentials' ids, for the server to close their sockets
// after the commit.
type RevokedIssued struct {
	CredentialsRevoked int
	HooksRevoked       int
	SignInLinksClosed  int
	InvitesClosed      int
	Credentials        []int64
}

// RevokeIssued revokes, in one IMMEDIATE transaction, every unrevoked
// credential and hook that principal issuerID issued to a principal other
// than itself, or stands behind at any number of steps (issue #3415), whoever
// made the last one (ADR-014 O13, design §12 A12): the owner's one confirmed
// step after a demotion, a disable or act_as_members going, revoking
// everything those answers listed. An expired but unrevoked credential is
// revoked too, as a sign-out everywhere does (revokePrincipalCredentialsTx).
// A credential or hook held by an owner is never revoked by it, as it is
// never listed (holderNotOwnerSQL): an ex-owner's issue to an owner stays.
//   - actorID is re-read under the write lock and must be an enabled,
//     non-hidden human owner (else ErrNotOwner): what an operator issued is
//     the owner's to end. actorID 0 is the system (a server under AuthOff),
//     as in RevokeAllCredentialsAs, and is not checked.
//   - issuerID must exist (else ErrPrincipalNotFound); a hidden one is
//     allowed, since the call acts on what it issued, not on it. An owner
//     is refused with ErrOwnerProtected: its issues are never listed, and
//     the mark is cleared first (PUT .../role) if they are to be ended.
//   - Each credential is revoked as DELETE /v1/credentials/{id} revokes it:
//     audited credential_revoked (reason=issued revoke-all), its sessions
//     ended, its holder's device links closed and, for a guest, the visit
//     ended. No owner's credential is among them, so the last-owner guard
//     has nothing to ask.
//   - Each hook is revoked and audited hook_revoked with the same reason.
//   - Each open sign-in link for somebody else that issuerID made, or stands
//     behind, is closed and audited sign_in_link_closed
//     (reason=issued_revoked; issue #3434): its use would issue a credential
//     that belongs on the list. A redemption serializes with this on the
//     write lock: one that came first left a credential, which is revoked
//     here, and one that comes after finds the link closed.
//   - Each open invite that issuerID made, or stands behind, is closed and
//     audited invite_closed with the same reason (issue #3556). Whoever
//     joined through it first stays.
//   - One issued_revoked_all row records the call and the counts, even when
//     all are zero.
func (s *Store) RevokeIssued(ctx context.Context, actor string, actorID, issuerID int64) (RevokedIssued, error) {
	var out RevokedIssued
	var runs []EndedRun
	var guests []EndedGuest
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out, runs, guests = RevokedIssued{}, nil, nil
		if actorID != 0 {
			actorP, found, err := queryPrincipal(ctx, tx, actorID)
			if err != nil {
				return err
			}
			if !found || actorP.DisabledAt != nil || actorP.HiddenAt != nil || actorP.Kind != PrincipalHuman || !actorP.IsOwner() || actorP.guestTarget() {
				return ErrNotOwner
			}
		}
		issuer, found, err := queryPrincipal(ctx, tx, issuerID)
		if err != nil {
			return err
		}
		if !found {
			return ErrPrincipalNotFound
		}
		if issuer.IsOwner() {
			return ErrOwnerProtected
		}
		now := credentialNow().Truncate(time.Millisecond)
		const reason = "issued revoke-all"

		// Read whole before the first write: what the owner was shown, and
		// what of it has expired since.
		rows, err := issuedRowsTx(ctx, tx, issuerID, sql.NullInt64{})
		if err != nil {
			return fmt.Errorf("store: revoke issued: %w", err)
		}
		for _, c := range rows {
			if c.kind != schema.IssuedCredential {
				continue
			}
			// No last-owner guard: no owner's credential is selected above,
			// so the sweep can never end the last way an owner signs in.
			res, err := tx.ExecContext(ctx,
				"UPDATE credentials SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", now.UnixMilli(), c.id)
			if err != nil {
				return fmt.Errorf("store: revoke issued: credential %d: %w", c.id, err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return fmt.Errorf("store: revoke issued: credential %d: %w", c.id, err)
			} else if n != 1 {
				return fmt.Errorf("store: revoke issued: credential %d: affected %d rows", c.id, n)
			}
			if err := appendAuditEventTx(ctx, tx, actor, "credential_revoked", principalActor(c.holder),
				credentialDetail(c.id, c.label)+" reason="+reason, now); err != nil {
				return err
			}
			if err := endCredentialNotificationsTx(ctx, tx, actor, c.id, now); err != nil {
				return err
			}
			if err := endCredentialSessionsTx(ctx, tx, actor, c.id, SessionEndedByRevocation, now, &runs); err != nil {
				return err
			}
			if err := closeDeviceLinksTx(ctx, tx, actor, c.holder, SignInLinkCloseCredentialRevoked, now); err != nil {
				return err
			}
			if err := endIfGuestTx(ctx, tx, actor, c.holder, schema.GuestEndOperator, now, &runs, &guests); err != nil {
				return err
			}
			out.Credentials = append(out.Credentials, c.id)
		}
		out.CredentialsRevoked = len(out.Credentials)

		for _, h := range rows {
			if h.kind != schema.IssuedHook {
				continue
			}
			res, err := tx.ExecContext(ctx,
				"UPDATE hooks SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", now.UnixMilli(), h.id)
			if err != nil {
				return fmt.Errorf("store: revoke issued: hook %d: %w", h.id, err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return fmt.Errorf("store: revoke issued: hook %d: %w", h.id, err)
			} else if n != 1 {
				return fmt.Errorf("store: revoke issued: hook %d: affected %d rows", h.id, n)
			}
			if err := appendAuditEventTx(ctx, tx, actor, "hook_revoked", principalActor(h.holder),
				hookDetail(h.id, h.channelID, h.label)+" reason="+reason, now); err != nil {
				return err
			}
			out.HooksRevoked++
		}
		// After the credentials, whose revocation closes their holders'
		// device links: those are closed once, for that reason.
		if out.SignInLinksClosed, err = closeIssuedSignInLinksTx(ctx, tx, actor, issuerID, now); err != nil {
			return err
		}
		made, err := countOpenCreatorInvitesTx(ctx, tx, issuerID, selectEveryInvite, now)
		if err != nil {
			return err
		}
		if err := closeCreatorInvitesTx(ctx, tx, actor, issuerID, selectEveryInvite, InviteCloseIssuedRevoked, now); err != nil {
			return err
		}
		behind, err := closeInvitesBehindTx(ctx, tx, actor, issuerID, InviteCloseIssuedRevoked, now)
		if err != nil {
			return err
		}
		out.InvitesClosed = made + behind
		return appendAuditEventTx(ctx, tx, actor, AuditIssuedRevokedAll, principalActor(issuerID),
			fmt.Sprintf("credentials=%d hooks=%d sign_in_links=%d invites=%d", out.CredentialsRevoked, out.HooksRevoked, out.SignInLinksClosed, out.InvitesClosed), now)
	})
	if err != nil {
		return RevokedIssued{}, err
	}
	s.announceRunsEnded(runs)
	s.announceGuestsEnded(guests)
	return out, nil
}
