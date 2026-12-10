package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The setup choice (Permissions V2 B1, issue #2674,
// docs/design/permissions-v2/03-design.md §4.1): one stored row saying how
// the server's permissions began. Migration 69 (setup_choice_migration.go)
// creates it, pending on a new database and existing on one with history.
//
// No authorization check reads it. The cells of the permissions document
// stay authoritative; the row exists so a client knows whether to ask the
// owner, and so the audit trail says how the server began. The permissions
// answers carry it (PermissionsDocument.SetupChoice), and nothing else in
// the store reads it.

// ErrSetupAlreadyChosen: the setup choice is no longer pending, so it cannot
// be made (again). HTTP 409 setup_already_chosen.
var ErrSetupAlreadyChosen = errors.New("store: the setup choice has already been made")

// SetupChoiceRecord is the stored setup choice.
type SetupChoiceRecord struct {
	// Choice is pending, open, restricted or existing.
	Choice schema.SetupChoice
	// ChosenBy is the owner who chose open or restricted; 0 for pending and
	// existing, which no person chose.
	ChosenBy int64
	// ChosenAt is when the choice was made, or when the server was frozen as
	// existing; zero while pending.
	ChosenAt time.Time
}

// setupChoiceTx reads the stored setup choice in tx. A missing row, or a
// value this build does not know, is an error: migration 69 always writes
// the row and its CHECK admits only the four values, so either means the
// database was changed by hand, and nothing is guessed.
func setupChoiceTx(ctx context.Context, tx execer) (SetupChoiceRecord, error) {
	var choice string
	var chosenBy, chosenAt sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT choice, chosen_by, chosen_at FROM setup_choice WHERE id = 1`).Scan(&choice, &chosenBy, &chosenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SetupChoiceRecord{}, errors.New("store: the setup choice row is missing")
	}
	if err != nil {
		return SetupChoiceRecord{}, fmt.Errorf("store: read the setup choice: %w", err)
	}
	r := SetupChoiceRecord{Choice: schema.SetupChoice(choice), ChosenBy: chosenBy.Int64}
	if !r.Choice.Valid() {
		return SetupChoiceRecord{}, fmt.Errorf("store: the stored setup choice %q is not one this build knows", choice)
	}
	if chosenAt.Valid {
		r.ChosenAt = time.UnixMilli(chosenAt.Int64)
	}
	return r, nil
}

// SetupChoice reads the stored setup choice, in one read transaction.
func (s *Store) SetupChoice(ctx context.Context) (SetupChoiceRecord, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SetupChoiceRecord{}, fmt.Errorf("store: setup choice: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return setupChoiceTx(ctx, tx)
}

// recordSetupChoiceTx records choice, made by the owner chosenBy at now, in
// tx, and only while the stored choice is still pending: otherwise it
// returns ErrSetupAlreadyChosen and writes nothing. The pending test and the
// write are one statement, so two calls cannot both succeed.
//
// It records the choice and nothing else. The caller runs it inside its own
// IMMEDIATE write transaction, and there decides everything else (design
// §4.1, B1b): that chosenBy is an owner now, the revision, every cell the
// choice writes, and the setup_chosen audit row. choice must be open or
// restricted (only the migration records existing), and chosenBy a
// principal.
func recordSetupChoiceTx(ctx context.Context, tx execer, choice schema.SetupChoice, chosenBy int64, now time.Time) error {
	if !choice.Choosable() {
		return fmt.Errorf("store: %q is not a setup choice an owner can make", choice)
	}
	if chosenBy <= 0 {
		return errors.New("store: a setup choice is made by a principal")
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE setup_choice SET choice = ?, chosen_by = ?, chosen_at = ? WHERE id = 1 AND choice = 'pending'`,
		string(choice), chosenBy, now.Truncate(time.Millisecond).UnixMilli())
	if err != nil {
		return fmt.Errorf("store: record the setup choice: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: record the setup choice: %w", err)
	}
	if n == 0 {
		return ErrSetupAlreadyChosen
	}
	return nil
}
