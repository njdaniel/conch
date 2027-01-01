package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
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

// The setup write (Permissions V2 B1b, issue #2675, design §4.1): the one
// exported way to make the setup choice, for PUT /v1/permissions/setup and
// the bootstrap commands' --members flag. chooseSetupTx is the only caller of
// recordSetupChoiceTx, which is the only writer of the setup_choice row
// (TestSetupChoiceHasOneWriter pins both).

// ErrSetupOwnerRequired: the caller of a setup choice is not an owner as the
// write transaction reads it (an operator, a member, an agent, a guest, a
// disabled or hidden owner, a principal that no longer exists, or a request
// the admin door dispatched). Nothing was written. HTTP 403 forbidden.
var ErrSetupOwnerRequired = errors.New("store: only an owner makes the setup choice")

// SetupChoiceWrite is the outcome of a setup choice.
type SetupChoiceWrite struct {
	// Document is the permissions document after the choice.
	Document PermissionsDocument
	// Changes are the cells whose value the choice changed, in catalog
	// order, member before operator; empty when it changed none. Never nil.
	Changes []PermissionCellChange
	// Limits are the limits whose stored value the choice changed (the
	// profile's lifetime channel cap), in schema.PermissionLimits order.
	// Never nil.
	Limits []LimitChange
	// Profile is the member profile the choice stored (setupProfile): open
	// stores Community, restricted Private (ADR-014 amendment D-B6-2).
	Profile schema.MemberProfile
	// TurnedOff are the member cells that were on and that the choice
	// turned off, in catalog order.
	TurnedOff []schema.Permission
	// TurnedOn are the member cells that were off and that the choice
	// turned on, in catalog order. Only open turns a member cell on:
	// restricted never does (design §4.1). Never nil.
	TurnedOn []schema.Permission
	// Clamped are the member cells the choice's profile turns on but that it
	// left off because the operator cell is off (members never exceed
	// operators), in catalog order. Never nil.
	Clamped []schema.Permission
	// ClampedLimits are the limits the profile sets above the host's
	// ceiling, which the choice stored at the ceiling instead. Never nil.
	ClampedLimits []schema.PermissionLimit
}

// ChooseSetup makes the setup choice req.Choice for the principal actorID
// (PUT /v1/permissions/setup). It runs in one IMMEDIATE transaction
// (chooseSetupTx), which re-reads actorID's owner mark and the stored choice
// under the write lock, so a caller demoted after the route guard read it, or
// a second call racing the first, is refused there with nothing written.
// The revision is req.Revision's compare-and-set, as for PUT /v1/permissions.
func (s *Store) ChooseSetup(ctx context.Context, actorID int64, req schema.PermissionsSetupRequestV1, now time.Time) (SetupChoiceWrite, error) {
	if err := req.Validate(); err != nil {
		return SetupChoiceWrite{}, &PermissionError{Err: ErrPermissionsInvalid, Reason: strings.TrimPrefix(err.Error(), "schema: ")}
	}
	now = now.Truncate(time.Millisecond)
	revision := req.Revision
	var out SetupChoiceWrite
	var moved []RoomOwnerChange
	err := s.withPrivateCallTx(ctx, func(tx execer) error {
		moved = nil
		var err error
		out, err = chooseSetupTx(ctx, tx, s, actorID, req.Choice, &revision, now)
		if err != nil {
			return err
		}
		// The choice's cells move every non-owner sponsor's ceiling (issue
		// #3150).
		if len(out.Changes) > 0 {
			if err := reconcileAllCeilingsTx(ctx, tx, principalActor(actorID), now); err != nil {
				return err
			}
			// Nor does anyone keep a temporary room they may no longer own
			// (issue #3237).
			if err := s.settleRoomOwnersTx(ctx, tx, &moved, now); err != nil {
				return err
			}
		}
		for _, change := range out.Changes {
			if change.Permission == schema.PermUseVoice && !change.Granted {
				return reconcilePrivateCalls(ctx, tx, now)
			}
		}
		return nil
	})
	if err != nil {
		return SetupChoiceWrite{}, err
	}
	s.announceRoomOwners(moved)
	return out, nil
}

// chooseSetupTx makes the setup choice in tx, for the principal actorID, in
// this order (design §4.1, the security review of 2026-12-08); s holds the
// host's ceilings:
//
//  1. the caller, re-read here: an enabled, visible human who is not a guest
//     and is an owner now, in a context the admin door did not dispatch;
//     else ErrSetupOwnerRequired. It does not ask change_server_settings,
//     which an operator or an AI administrator may hold: only an owner
//     chooses;
//  2. the stored choice, pending, compared and set in one statement
//     (recordSetupChoiceTx); else ErrSetupAlreadyChosen;
//  3. the revision, when wantRevision is given: ErrPermissionsStale unless
//     it is the current one. The bootstrap commands pass nil: they run
//     offline, before anyone has read a revision;
//  4. every configurable cell gets an explicit row: the member column the
//     choice's member profile as B6 wrote it (setupProfile; ADR-014
//     amendment D-B6-2: open is Community, restricted is Private; a cell
//     chosen by name only, create_temporary_rooms, keeps its value as it
//     stands, D-B3-7), each cell clamped to the
//     operator cell as it stands (members never exceed operators), and the
//     operator column as it stands. Restricted never turns a member cell
//     on: its member value is the profile's AND the cell as it stands AND
//     the operator cell, so a cell an owner turned off before choosing
//     stays off. Open may turn a member cell on and lists those in on=. A
//     later change of a default then cannot move a server whose owner
//     answered;
//  5. every limit the profile sets is stored explicitly, at the profile's
//     value or, where the host's ceiling is lower, at the ceiling (listed
//     in ClampedLimits). Unlike a profile chosen through PUT
//     /v1/permissions, the setup choice clamps rather than refuses: it is
//     the owner's one answer to a new server, and a clamp only narrows;
//  6. the label: the choice's profile, set by the owner now. The setup
//     card's clamps only narrow, so the label never claims more than the
//     cells give.
//
// It always appends setup_chosen (actor the owner; detail the choice,
// chosen_by, chosen_at, the member cells turned off, those turned on and
// those clamped, the profile and the limits clamped) and profile_chosen,
// and moves the revision on by one (the label always changes: the choice
// was pending). Only when a cell's value or a limit changed does it append
// permissions_changed and the link suspension rows, as putPermissionsTx
// does. Any refusal returns before anything is kept: the caller's
// transaction rolls back.
func chooseSetupTx(ctx context.Context, tx execer, s *Store, actorID int64, choice schema.SetupChoice, wantRevision *int64, now time.Time) (SetupChoiceWrite, error) {
	profile, ok := setupProfile(choice)
	if !ok {
		return SetupChoiceWrite{}, &PermissionError{Err: ErrPermissionsInvalid, Reason: fmt.Sprintf("%q is not a setup choice an owner can make", choice)}
	}
	table, ok := profileTableOf(profile)
	if !ok {
		return SetupChoiceWrite{}, fmt.Errorf("store: no table for the %s profile", profile)
	}
	// The setup choice is not a profile chosen by name (D-B3-7): it writes
	// the cells B6 wrote, and a later cell (create_temporary_rooms) keeps
	// its value as it stands, its default on a server that never changed it.
	table = table.asB6()
	// 1. The owner mark, as this transaction reads it.
	if adminDispatched(ctx) {
		return SetupChoiceWrite{}, ErrSetupOwnerRequired
	}
	p, found, err := queryPrincipal(ctx, tx, actorID)
	if err != nil {
		return SetupChoiceWrite{}, err
	}
	if !found || p.Kind != PrincipalHuman || p.guestTarget() || p.DisabledAt != nil || p.HiddenAt != nil || !p.IsOwner() {
		return SetupChoiceWrite{}, ErrSetupOwnerRequired
	}
	// 2. Pending, compared and set.
	if err := recordSetupChoiceTx(ctx, tx, choice, actorID, now); err != nil {
		return SetupChoiceWrite{}, err
	}
	// 3. The revision.
	rev, _, err := readPermissionsRevisionTx(ctx, tx)
	if err != nil {
		return SetupChoiceWrite{}, err
	}
	if wantRevision != nil && *wantRevision != rev {
		return SetupChoiceWrite{}, &PermissionError{Err: ErrPermissionsStale,
			Reason: fmt.Sprintf("the document is at revision %d, not %d", rev, *wantRevision)}
	}
	// 4. Every configurable cell.
	before, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return SetupChoiceWrite{}, err
	}
	member := make(map[schema.Permission]bool, len(table.member))
	for _, c := range table.member {
		member[schema.Permission(c.permission)] = c.granted
	}
	out := SetupChoiceWrite{Profile: profile, Changes: []PermissionCellChange{}, Limits: []LimitChange{},
		TurnedOff: []schema.Permission{}, TurnedOn: []schema.Permission{}, Clamped: []schema.Permission{},
		ClampedLimits: []schema.PermissionLimit{}}
	var write []PermissionCellChange
	for _, perm := range schema.Permissions {
		for _, r := range permissionColumns {
			if fixed, _ := perm.Fixed(r); fixed {
				continue
			}
			v := before.cell(r, perm)
			if named, ok := member[perm]; ok && r == schema.PermissionRoleMember {
				v = named
			}
			if r == schema.PermissionRoleMember {
				if v && !before.cell(schema.PermissionRoleOperator, perm) {
					v = false
					out.Clamped = append(out.Clamped, perm)
				}
				if choice == schema.SetupChoiceRestricted && !before.cell(r, perm) {
					// Restricted never raises a member cell.
					v = false
				}
				if before.cell(r, perm) && !v {
					out.TurnedOff = append(out.TurnedOff, perm)
				}
				if !before.cell(r, perm) && v {
					out.TurnedOn = append(out.TurnedOn, perm)
				}
			}
			write = append(write, PermissionCellChange{Role: r, Permission: perm, Granted: v})
			if before.cell(r, perm) != v {
				out.Changes = append(out.Changes, PermissionCellChange{Role: r, Permission: perm, Granted: v})
			}
		}
	}
	after := before.with(write)
	if err := checkPermissionDoc(after); err != nil {
		return SetupChoiceWrite{}, err
	}
	// 5. The profile's limits, at most their ceilings.
	var limitReq []schema.PermissionLimitChangeV1
	for _, l := range table.limits {
		limit, n := schema.PermissionLimit(l.limit), l.value
		ceiling, err := s.ceiling(limit)
		if err != nil {
			return SetupChoiceWrite{}, err
		}
		if ceiling.Set && n > ceiling.N {
			n = ceiling.N
			out.ClampedLimits = append(out.ClampedLimits, limit)
		}
		limitReq = append(limitReq, schema.PermissionLimitChangeV1{Limit: limit, Value: &n})
	}
	limits, err := s.limitChangesTx(ctx, tx, limitReq)
	if err != nil {
		return SetupChoiceWrite{}, err
	}
	if limits != nil {
		out.Limits = limits
	}
	if err := writeMemberCellsTx(ctx, tx, write, now); err != nil {
		return SetupChoiceWrite{}, err
	}
	actor := principalActor(actorID)
	if err := writeLimitChangesTx(ctx, tx, actor, out.Limits, now); err != nil {
		return SetupChoiceWrite{}, err
	}
	// 6. The label.
	if err := writeMemberProfileTx(ctx, tx, profile, actorID, now); err != nil {
		return SetupChoiceWrite{}, err
	}
	if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionSetupChosen, "server",
		setupChosenDetail(choice, actor, now, out), now); err != nil {
		return SetupChoiceWrite{}, err
	}
	if err := writePermissionsRevisionTx(ctx, tx, rev+1, now); err != nil {
		return SetupChoiceWrite{}, err
	}
	if len(out.Changes) > 0 || len(out.Limits) > 0 {
		detail := []string{"revision=" + strconv.FormatInt(rev+1, 10), "profile=" + string(profile), "setup=" + string(choice)}
		for _, c := range out.Changes {
			detail = append(detail, fmt.Sprintf("%s.%s=%t->%t", c.Role, c.Permission, !c.Granted, c.Granted))
		}
		for _, c := range out.Limits {
			detail = append(detail, limitAuditDetail(c))
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditPermissionsChanged, "server", strings.Join(detail, ";"), now); err != nil {
			return SetupChoiceWrite{}, err
		}
		if err := auditLinkSuspensionsTx(ctx, tx, before, after, now); err != nil {
			return SetupChoiceWrite{}, err
		}
	}
	if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionProfileChosen, "server",
		profileChosenDetail(profile, "setup:"+string(choice), actor, now), now); err != nil {
		return SetupChoiceWrite{}, err
	}
	if out.Document, err = permissionsDocumentTx(ctx, tx); err != nil {
		return SetupChoiceWrite{}, err
	}
	return out, nil
}

// setupChosenDetail is the setup_chosen audit detail:
// choice=<c>;chosen_by=<actor>;chosen_at=<unix ms>;off=<cells>;on=<cells>;clamped=<cells>;profile=<p>;clamped_limits=<limits>,
// each cell list member.<permission> joined by ",", the limits by name
// joined by ",", and a list empty when there is none.
func setupChosenDetail(choice schema.SetupChoice, actor string, at time.Time, w SetupChoiceWrite) string {
	cells := func(perms []schema.Permission) string {
		out := make([]string, 0, len(perms))
		for _, p := range perms {
			out = append(out, string(schema.PermissionRoleMember)+"."+string(p))
		}
		return strings.Join(out, ",")
	}
	limits := make([]string, 0, len(w.ClampedLimits))
	for _, l := range w.ClampedLimits {
		limits = append(limits, string(l))
	}
	return strings.Join([]string{
		"choice=" + string(choice),
		"chosen_by=" + actor,
		"chosen_at=" + strconv.FormatInt(at.UnixMilli(), 10),
		"off=" + cells(w.TurnedOff),
		"on=" + cells(w.TurnedOn),
		"clamped=" + cells(w.Clamped),
		"profile=" + string(w.Profile),
		"clamped_limits=" + strings.Join(limits, ","),
	}, ";")
}
