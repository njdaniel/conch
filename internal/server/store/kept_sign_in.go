package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

const keptOperatorSignInLabel = "kept operator sign-in"

// completeOperatorSessionTx runs only after a pending login has verified
// both factors and spent the challenge.
func completeOperatorSessionTx(ctx context.Context, tx execer, principalID int64, token, device string, disableKeep bool, now time.Time) (schema.CredentialV1, error) {
	if device != "" && !disableKeep {
		var enabled bool
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE((SELECT keep_operator_signin FROM server_mode WHERE id = 1), 1)").Scan(&enabled); err != nil {
			return schema.CredentialV1{}, fmt.Errorf("store: read kept operator sign-in policy: %w", err)
		}
		if enabled {
			return insertKeptOperatorSignInTx(ctx, tx, principalID, token, device, now)
		}
	}
	cred, err := insertOperatorSessionTx(ctx, tx, principalID, token, now)
	if err != nil {
		return schema.CredentialV1{}, err
	}
	// The password and the code just verified are the recent proof
	// (design §5.3, issue #1033), on this session alone.
	if err := setRecentAuthTx(ctx, tx, cred.ID, now.Add(schema.RecentAuthLifetimeSeconds*time.Second)); err != nil {
		return schema.CredentialV1{}, err
	}
	return cred, nil
}

func insertKeptOperatorSignInTx(ctx context.Context, tx execer, principalID int64, token, device string, now time.Time) (schema.CredentialV1, error) {
	hard := now.Add(schema.KeptOperatorSignInHardSeconds * time.Second)
	idle := schema.KeptOperatorSignInIdleSeconds * time.Second
	cred, err := insertCredentialTx(ctx, tx, principalID, keptOperatorSignInLabel, token, now, &hard, 0, principalID, madeBySelf)
	if err != nil {
		return schema.CredentialV1{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE credentials SET kept = 1, device_name = ?, idle_ms = ? WHERE id = ?", device, idle.Milliseconds(), cred.ID); err != nil {
		return schema.CredentialV1{}, fmt.Errorf("store: kept operator sign-in: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO account_notices (principal_id, kind, by_name, at, device_name) VALUES (?, ?, '', ?, ?)",
		principalID, string(schema.AccountNoticeKindOperatorSignInKept), now.UnixMilli(), device); err != nil {
		return schema.CredentialV1{}, fmt.Errorf("store: notice of kept operator sign-in: %w", err)
	}
	kept, idleAt := true, schema.NewTimestamp(now.Add(idle))
	cred.Kept, cred.DeviceName, cred.IdleExpiresAt = &kept, device, &idleAt
	return cred, nil
}

// renewKeptOperatorSignIn moves the idle deadline on use. Once the idle
// deadline meets the hard deadline further use cannot extend it. Each
// day's audit and the renewal it records commit together.
func (s *Store) renewKeptOperatorSignIn(ctx context.Context, credID, principalID, hardAt int64, idle credentialIdle, auditedAt sql.NullInt64, now time.Time) error {
	last := idle.createdAt
	if idle.lastUsedAt.Valid {
		last = idle.lastUsedAt.Int64
	}
	ms := now.UnixMilli()
	if last >= ms || last+idle.idleMs.Int64 >= hardAt {
		return nil
	}
	lastAudit := idle.createdAt
	if auditedAt.Valid {
		lastAudit = auditedAt.Int64
	}
	audit := ms-lastAudit >= credentialRenewStep.Milliseconds()
	// Check against the latest row so racing uses only move the clock
	// forward, and so no renewal can revive an expired or revoked sign-in.
	const update = `UPDATE credentials SET last_used_at = ?
		WHERE id = ? AND kept = 1 AND revoked_at IS NULL AND expires_at > ?
		  AND COALESCE(last_used_at, created_at) < ?
		  AND COALESCE(last_used_at, created_at) + idle_ms > ?
		  AND COALESCE(last_used_at, created_at) + idle_ms < expires_at
		  AND auth_generation = (SELECT auth_generation FROM principals WHERE id = credentials.principal_id)`
	ctx = context.WithoutCancel(ctx)
	if !audit {
		_, err := s.db.ExecContext(ctx, update, ms, credID, ms, ms, ms)
		return err
	}
	return s.withImmediateTx(ctx, func(tx execer) error {
		res, err := tx.ExecContext(ctx, update, ms, credID, ms, ms, ms)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		res, err = tx.ExecContext(ctx, `UPDATE credentials SET kept_renewal_audited_at = ?
			WHERE id = ? AND COALESCE(kept_renewal_audited_at, created_at) <= ?`,
			ms, credID, ms-credentialRenewStep.Milliseconds())
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		actor := principalActor(principalID)
		return appendAuditEventTx(ctx, tx, actor, schema.AuditActionCredentialRenewed, actor, credentialDetail(credID, keptOperatorSignInLabel), now)
	})
}
