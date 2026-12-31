package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"
)

// Whose invites close with a person (issue #3556).
//
// An open invite is treated like an open sign-in link (openSignInLinksTx): a
// disable, a demotion and the owner's sweep (RevokeIssued) each close the ones
// the person stands behind, which somebody else made with a credential of
// theirs, at any number of steps. The ones they made themselves close too
// (closeCreatorInvitesTx), but for a demotion, which leaves those a member in
// their new state could hold (selectDemotedInvites).
//
// invites.credential_issuer names the one other person behind an invite, and
// is 0 where there are several or they cannot be told. For those,
// invite_credentials keeps what a credential, a hook and a sign-in link keep in
// made_with: the credential the walk of credential_chain.go starts from.
//
// Not every 0 has a row: an invite from before the table has none. Who stands
// behind it is not known, so it closes only with its own maker.

// inviteCredentialsMigration is the migration invite_credentials. There is no
// foreign key, as for made_with.
var inviteCredentialsMigration = []string{
	`CREATE TABLE invite_credentials (
		invite_id INTEGER PRIMARY KEY,
		made_with INTEGER NOT NULL CHECK (made_with > 0)
	)`,
}

// recordInviteCredentialTx records what invite inviteID, just made by
// creatorID in the request ctx carries, was made with, where issuer, its
// credential_issuer, cannot say who stands behind it.
func recordInviteCredentialTx(ctx context.Context, tx execer, inviteID, creatorID, issuer int64) error {
	if issuer != 0 {
		return nil
	}
	madeWith, err := madeWithTx(ctx, tx, creatorID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO invite_credentials (invite_id, made_with) VALUES (?, ?)", inviteID, madeWith); err != nil {
		return fmt.Errorf("store: record what invite %d was made with: %w", inviteID, err)
	}
	return nil
}

// closeInvitesBehindTx closes every open invite somebody else made that
// principalID stands behind, writing one invite_closed row each with reason,
// and returns how many. Whatever its kind, expiry and channels: an invite used
// in part closes too, and its joiners stay. As for sign-in links, an owner
// stands behind nothing here, and a maker found before a chain stops adding up
// counts. The caller holds the write lock, so a redemption either came first
// or finds the invite closed.
func closeInvitesBehindTx(ctx context.Context, tx execer, actor string, principalID int64, reason string, now time.Time) (int, error) {
	if owner, err := ownerMarkTx(ctx, tx, principalID); err != nil || owner {
		return 0, err
	}
	found, err := openInvitesTx(ctx, tx, now,
		" AND i.created_by <> ? AND (i.credential_issuer = ? OR c.made_with IS NOT NULL)", principalID, principalID)
	if err != nil {
		return 0, err
	}
	seen := chainSteps{}
	n := 0
	for _, o := range found {
		if o.issuer.Int64 != principalID {
			makers, err := rowMakersTx(ctx, tx, seen, o.madeWith, o.createdBy, o.createdBy)
			if err != nil {
				return 0, err
			}
			if !slices.Contains(makers.ids, principalID) {
				continue
			}
		}
		if err := closeOpenInviteTx(ctx, tx, actor, o, reason, now); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// openInvite is an invite that could still be used. issuer is its
// credential_issuer, and madeWith its row in invite_credentials, NULL for none.
type openInvite struct {
	id, createdBy, uses int64
	kind, link          string
	issuer, madeWith    sql.NullInt64
}

// openInvitesTx reads the invites usable at now (not closed, not used up and
// not expired) that also satisfy where, a fixed SQL condition over invites i
// and invite_credentials c whose ? placeholders take args, by id.
func openInvitesTx(ctx context.Context, tx execer, now time.Time, where string, args ...any) ([]openInvite, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT i.id, i.created_by, i.uses, i.kind, i.link, i.credential_issuer, c.made_with
		 FROM invites i LEFT JOIN invite_credentials c ON c.invite_id = i.id
		 WHERE closed_at IS NULL AND expires_at > ? AND (max_uses IS NULL OR uses < max_uses)`+where+" ORDER BY i.id",
		append([]any{now.UnixMilli()}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("store: list open invites: %w", err)
	}
	var found []openInvite
	for rows.Next() {
		var o openInvite
		if err := rows.Scan(&o.id, &o.createdBy, &o.uses, &o.kind, &o.link, &o.issuer, &o.madeWith); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: list open invites: scan: %w", err)
		}
		found = append(found, o)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("store: list open invites: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list open invites: %w", err)
	}
	return found, nil
}
