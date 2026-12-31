package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// AuditVoicePermissionChanged is the audit action of a change to a person's
// or an agent's voice switch (ADR-013 decision 4, issue #984; agents: ADR-014
// A4, issue #3241): subject principal:<id>, detail voice_allowed=<bool>.
const AuditVoicePermissionChanged = "voice_permission_changed"

// ErrNotAPerson is returned for an agent target by a switch that only people
// have (SetDMAllowed). An agent has a voice switch (SetVoiceAllowed).
var ErrNotAPerson = errors.New("store: not a person")

// SetVoiceAllowed switches a person's or an agent's voice on or off, the
// brake under the role's use_voice cell (ADR-014 design §5; an agent's is the
// member cell, ADR-014 A4). It audits voice_permission_changed
// in the same transaction and does nothing, and writes nothing, when the value
// already stands. callerID is the writer whose manage_members is rechecked in
// the transaction (ErrPermissionDenied); 0 means no caller (authentication off). A hidden or unknown id is ErrPrincipalNotFound (one answer,
// so the route does not tell them apart).
// A caller who is not an owner gets ErrOwnerProtected for an owner target
// (ADR-010); whether the caller is an owner is read here, under the write
// lock, from callerID, never from the request's snapshot of them. Losing voice
// revokes the person's private call. The caller runs the media hook after commit.
func (s *Store) SetVoiceAllowed(ctx context.Context, actor string, callerID, principalID int64, allowed bool) (changed bool, err error) {
	changed, _, err = s.setVoiceAllowed(ctx, actor, callerID, principalID, allowed, false)
	return changed, err
}

// SetVoiceAllowedDry is SetVoiceAllowed, run to the end of its
// transaction and rolled back (Permissions V2 B7a, permissions_dry_run.go):
// the same checks and refusals, nothing committed, and the consequences,
// naming only the principals callerID may see now.
func (s *Store) SetVoiceAllowedDry(ctx context.Context, actor string, callerID, principalID int64, allowed bool) (changed bool, c DryRunConsequences, err error) {
	return s.setVoiceAllowed(ctx, actor, callerID, principalID, allowed, true)
}

func (s *Store) setVoiceAllowed(ctx context.Context, actor string, callerID, principalID int64, allowed, dry bool) (changed bool, c DryRunConsequences, err error) {
	now := time.Now().Truncate(time.Millisecond)
	var moved []RoomOwnerChange
	err = s.withPrivateCallTx(ctx, func(tx execer) error {
		moved = nil
		write := func() error {
			if err := setVoiceAllowedTx(ctx, tx, actor, callerID, principalID, allowed, now, &changed); err != nil || !changed {
				return err
			}
			// Whoever may not use voice owns no temporary room (issue #3237).
			return s.settleRoomOwnersTx(ctx, tx, &moved, now, principalID)
		}
		if !dry {
			return write()
		}
		var err error
		c, err = s.dryRunTx(ctx, tx, callerID, now, write)
		return err
	})
	if err = finishDryRun(err); err != nil {
		return false, DryRunConsequences{}, err
	}
	if !dry {
		s.announceRoomOwners(moved)
	}
	return changed, c, nil
}

// setVoiceAllowedTx is SetVoiceAllowed's transaction; it sets *changed.
func setVoiceAllowedTx(ctx context.Context, tx execer, actor string, callerID, principalID int64, allowed bool, now time.Time, changed *bool) error {
	*changed = false
	forbidOwner := false // no caller (authentication off): no owner protection
	// The caller's authority is asked again under the write lock, before
	// the target is touched (admin-roles §7.1): a caller who lost
	// manage_members since the route guard brakes nobody. callerID 0 is
	// authentication off, which has no caller to ask.
	if callerID != 0 {
		held, err := permittedTx(ctx, tx, callerID, schema.PermManageMembers)
		if err != nil {
			return err
		}
		if !held {
			return &PermissionError{Err: ErrPermissionDenied, Permission: schema.PermManageMembers,
				Reason: "switching a person's or an agent's voice needs manage_members"}
		}
		var role string
		var owner bool
		if err := tx.QueryRowContext(ctx, "SELECT role, owner FROM principals WHERE id = ?", callerID).Scan(&role, &owner); err != nil {
			return fmt.Errorf("store: set voice_allowed: read caller: %w", err)
		}
		forbidOwner = Role(role) != RoleOperator || !owner
	}
	var (
		cur    bool
		hidden sql.NullInt64
	)
	switch err := tx.QueryRowContext(ctx, "SELECT voice_allowed, hidden_at FROM principals WHERE id = ?", principalID).Scan(&cur, &hidden); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrPrincipalNotFound
	case err != nil:
		return fmt.Errorf("store: set voice_allowed: find principal: %w", err)
	}
	if hidden.Valid {
		return ErrPrincipalNotFound
	}
	if err := ownerProtectedTx(ctx, tx, principalID, forbidOwner); err != nil {
		return err
	}
	if cur == allowed {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE principals SET voice_allowed = ? WHERE id = ?", boolInt(allowed), principalID); err != nil {
		return fmt.Errorf("store: set voice_allowed: %w", err)
	}
	if !allowed {
		if err := revokeHeldPrivateCall(ctx, tx, principalID, 0, 0, now); err != nil {
			return err
		}
	}
	*changed = true
	return appendAuditEventTx(ctx, tx, actor, AuditVoicePermissionChanged, principalActor(principalID),
		fmt.Sprintf("voice_allowed=%t", allowed), now)
}
