package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// The chain behind a credential (issue #3415).
//
// credentials.issued_by names the principal whose request made a credential
// (issue #1024), which is what the audit row's actor says. It does not say
// that the request itself came with a credential somebody else made: an
// operator who made a colleague's credential and, with it, made another in
// the colleague's name would leave a second one that reads as the colleague's
// own. made_with is the missing step: the credential the maker acted with.
// Following it gives everyone who stands behind a credential, and an act
// made with somebody else's credential counts as each of theirs as well
// (ADR-010 amendment of 2026-12-19, item 4).
//
// made_with is on credentials, hooks and sign_in_links, written once with the
// row and never changed:
//
//   - NULL: the row is from before the column (migration 93). What came
//     before it is not known and cannot be found out, so the walk ends there.
//     The one maker such a row records still counts. Every new row stores a
//     value (TestMadeWithEveryInsert), so a NULL is never a new row that
//     forgot; the one exception is a credential redeemed from a link that is
//     itself from before the column, which stores the link's NULL.
//   - 0: nobody else's credential stands behind the row: it was made by a
//     password or passkey sign-in, on the host, by an invite, a guest visit
//     or open sign-up, or by somebody acting with a sign-in of their own.
//   - an id: the nearest credential behind the row that somebody else made
//     for its holder, or that is itself from before the column.
//
// Storing the nearest one, not simply the one used, keeps a person who
// rotates their own credential every month from growing a chain: only a
// step through somebody else's hands adds a link.
//
// There is no foreign key: 0 is stored, as in invites.credential_issuer.
// Credentials are never deleted, so a link is always to an older row and the
// walk always ends. It checks that anyway and answers "unknown" for anything
// that does not add up, and for a chain past a bound, which is refused
// wherever it is asked what the makers may do.

// madeWithMigration is migration 93. agent_scope_requests records the
// credential the request came with itself, so that its makers can be told
// when the request is decided.
var madeWithMigration = []string{
	`ALTER TABLE credentials ADD COLUMN made_with INTEGER CHECK (made_with >= 0)`,
	`ALTER TABLE hooks ADD COLUMN made_with INTEGER CHECK (made_with >= 0)`,
	`ALTER TABLE sign_in_links ADD COLUMN made_with INTEGER CHECK (made_with >= 0)`,
	`ALTER TABLE agent_scope_requests ADD COLUMN credential_id INTEGER CHECK (credential_id >= 0)`,
}

const (
	// madeWithNone is made_with for a row no foreign credential stands
	// behind.
	madeWithNone int64 = 0
	// maxCredentialChain is how long a chain may be. Each link is a different
	// credential one person made for another; a longer one is not one anybody
	// needs, and its makers count as unknown. The walk still goes to the end
	// of it, so that everyone on record behind it is found and can have what
	// they issued listed and ended.
	maxCredentialChain = 32
)

// madeWithNothing is made_with for a credential no other one stands behind:
// a sign-in proved by the person, or one made by the host, an invite or a
// guest visit.
func madeWithNothing() sql.NullInt64 { return sql.NullInt64{Int64: madeWithNone, Valid: true} }

// credentialMakers is everyone who stands behind a credential other than its
// holder.
type credentialMakers struct {
	// ids are the makers, nearest first, each once. The holder is never among
	// them.
	ids []int64
	// unknown says the chain does not add up (a credential that is not the
	// holder's, a missing row, a step to a newer row), so ids may be
	// incomplete, or that it is past the bound (maxCredentialChain), when ids
	// are all there are. A caller that asks what they may do treats it as a
	// maker who may do nothing; the issued list and sweep (issued.go) go by
	// the ids there are.
	unknown bool
}

// foreign reports whether anybody but the holder stands behind the
// credential, or might.
func (m credentialMakers) foreign() bool { return m.unknown || len(m.ids) > 0 }

// nearest is the maker to name where one is named, 0 when none is on record.
func (m credentialMakers) nearest() int64 {
	if m.unknown || len(m.ids) == 0 {
		return 0
	}
	return m.ids[0]
}

// every reports whether ok holds for each maker. It is false when the makers
// are unknown and true when there is none.
func (m credentialMakers) every(ok func(id int64) (bool, error)) (bool, error) {
	if m.unknown {
		return false, nil
	}
	for _, id := range m.ids {
		if pass, err := ok(id); err != nil || !pass {
			return false, err
		}
	}
	return true, nil
}

// credentialStep is one credential as the walk reads it. maker is who made
// it: its issued_by, or for one redeemed from a sign-in link (issued_by NULL)
// the link's maker, or its holder when neither is on record (the host, an
// invite, a guest visit, or a row from before issued_by).
type credentialStep struct {
	holder, maker int64
	madeWith      sql.NullInt64
}

// credentialStepSQL reads one step. The link is found by its person, which has
// an index (sign_in_links_by_principal). The issued list and sweep
// (issuedRowsTx) name the link's maker by the same rule.
//
//nolint:gosec // G101: SQL over the credentials table, no secret.
const credentialStepSQL = `SELECT c.principal_id,
	COALESCE(c.issued_by,
	         (SELECT l.created_by FROM sign_in_links l WHERE l.principal_id = c.principal_id AND l.credential_id = c.id),
	         c.principal_id),
	c.made_with
 FROM credentials c WHERE c.id = ?`

func credentialStepTx(ctx context.Context, tx execer, credID int64) (credentialStep, bool, error) {
	var c credentialStep
	switch err := tx.QueryRowContext(ctx, credentialStepSQL, credID).Scan(&c.holder, &c.maker, &c.madeWith); {
	case errors.Is(err, sql.ErrNoRows):
		return credentialStep{}, false, nil
	case err != nil:
		return credentialStep{}, false, fmt.Errorf("store: read who made credential %d: %w", credID, err)
	}
	return c, true, nil
}

// chainSteps keeps the steps read in one transaction, for a caller that walks
// many chains: they share their older ends, and reading each again would cost
// the square of a long one. A nil one keeps nothing.
type chainSteps map[int64]credentialStep

func (seen chainSteps) read(ctx context.Context, tx execer, credID int64) (credentialStep, bool, error) {
	if c, ok := seen[credID]; ok {
		return c, true, nil
	}
	c, found, err := credentialStepTx(ctx, tx, credID)
	if seen != nil && found && err == nil {
		seen[credID] = c
	}
	return c, found, err
}

// credentialMakersTx returns everyone but holderID who stands behind credID,
// a credential of holderID: its maker, the maker of the credential that maker
// acted with, and so on to a credential nobody else made or one from before
// made_with. It says nothing about what those principals may do now; that is
// the caller's question, asked of each of them.
func credentialMakersTx(ctx context.Context, tx execer, credID, holderID int64) (credentialMakers, error) {
	return credentialMakersSeenTx(ctx, tx, nil, credID, holderID)
}

// credentialMakersSeenTx is credentialMakersTx for one of many credentials.
func credentialMakersSeenTx(ctx context.Context, tx execer, seen chainSteps, credID, holderID int64) (credentialMakers, error) {
	var out credentialMakers
	err := walkMakersTx(ctx, tx, seen, sql.NullInt64{Int64: credID, Valid: true}, holderID, holderID, &out)
	return out, err
}

// hookMakersTx is credentialMakersTx for a webhook, which posts as its
// principal: everyone but that principal who stands behind it. A hook nobody
// is on record for (the host's, or one from before issued_by) has none. A
// hook that does not exist is unknown. seen is as in chainSteps.
func hookMakersTx(ctx context.Context, tx execer, seen chainSteps, hookID int64) (credentialMakers, error) {
	var principalID int64
	var issuedBy, madeWith sql.NullInt64
	switch err := tx.QueryRowContext(ctx,
		"SELECT principal_id, issued_by, made_with FROM hooks WHERE id = ?", hookID).Scan(&principalID, &issuedBy, &madeWith); {
	case errors.Is(err, sql.ErrNoRows):
		return credentialMakers{unknown: true}, nil
	case err != nil:
		return credentialMakers{}, fmt.Errorf("store: read who made hook %d: %w", hookID, err)
	}
	maker := principalID
	if issuedBy.Valid {
		maker = issuedBy.Int64
	}
	return rowMakersTx(ctx, tx, seen, madeWith, maker, principalID)
}

// rowMakersTx is everyone but holder who stands behind a hook or a sign-in
// link of holder's that maker made and whose made_with is madeWith.
func rowMakersTx(ctx context.Context, tx execer, seen chainSteps, madeWith sql.NullInt64, maker, holder int64) (credentialMakers, error) {
	var out credentialMakers
	if maker != holder {
		out.ids = append(out.ids, maker)
	}
	err := walkMakersTx(ctx, tx, seen, madeWith, maker, holder, &out)
	return out, err
}

// walkMakersTx follows the chain from next, which must be a credential of
// holder, adding each maker other than subject to out. A chain past the bound
// is unknown and is followed all the same: every step goes to an older row, so
// it ends.
func walkMakersTx(ctx context.Context, tx execer, seen chainSteps, next sql.NullInt64, holder, subject int64, out *credentialMakers) error {
	for steps := 0; next.Valid && next.Int64 != madeWithNone; steps++ {
		if steps == maxCredentialChain {
			out.unknown = true
		}
		c, found, err := seen.read(ctx, tx, next.Int64)
		if err != nil {
			return err
		}
		// Each step is a credential of the one who made the step after it, and
		// is older than it.
		if !found || c.holder != holder {
			out.unknown = true
			return nil
		}
		if c.maker != subject && !slices.Contains(out.ids, c.maker) {
			out.ids = append(out.ids, c.maker)
		}
		if c.madeWith.Int64 >= next.Int64 {
			out.unknown = true
			return nil
		}
		next, holder = c.madeWith, c.maker
	}
	return nil
}

// actingMakersTx is credentialMakersTx for the credential the request in ctx
// authenticated with, whose holder is actorID. A request without one (the
// host, authentication off) or without a principal has none.
func actingMakersTx(ctx context.Context, tx execer, actorID int64) (credentialMakers, error) {
	credID, ok := actingCredential(ctx)
	if !ok || actorID == 0 {
		return credentialMakers{}, nil
	}
	return credentialMakersTx(ctx, tx, credID, actorID)
}

// madeWithTx is what a credential, hook or sign-in link made by actorID in the
// request ctx carries records in made_with.
func madeWithTx(ctx context.Context, tx execer, actorID int64) (sql.NullInt64, error) {
	credID, ok := actingCredential(ctx)
	if !ok || actorID == 0 {
		return madeWithNothing(), nil
	}
	return madeWithCredentialTx(ctx, tx, credID, actorID)
}

// madeWithCredentialTx is what a row made with credID, a credential of
// holderID, records in made_with: credID when somebody else made it, when it
// is from before made_with, and when it cannot be read as holderID's; else
// what stands behind credID itself. It refuses nothing: a row that points at
// a credential that does not add up is one whose makers are unknown, and is
// refused where makers count.
func madeWithCredentialTx(ctx context.Context, tx execer, credID, holderID int64) (sql.NullInt64, error) {
	c, found, err := credentialStepTx(ctx, tx, credID)
	if err != nil {
		return sql.NullInt64{}, err
	}
	if !found || c.holder != holderID || c.maker != holderID || !c.madeWith.Valid {
		return sql.NullInt64{Int64: credID, Valid: true}, nil
	}
	return c.madeWith, nil
}
