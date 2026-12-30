package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

const keptOperatorSignInLabel = "kept operator sign-in"

// keptActivityStep is how often a kept operator sign-in's uses move its idle
// deadline: at most once an hour, and not at every request, each of which
// would wait for the write lock (issue #3638). The recorded use is therefore
// at most a step older than the last one, so a sign-in ends at most an hour
// before its 14 days (desktop) or 7 days (Android) without use are over, and
// never after them. As for guestActivityStep, a sign-in with a short idle
// bound moves it once a guestActivityDivisor-th of its bound instead.
const keptActivityStep = time.Hour

// KeepSignIn is an operator's opt-in to a kept sign-in (ADR-012 and its
// phone amendment): the client that declared it, which picks the bounds
// (schema.KeptSignInLifetimes), and the device name the sign-in is listed
// under. The zero value is no opt-in. The server fills it only for an
// explicit opt-in from a client that may keep one.
type KeepSignIn struct {
	Client string
	Device string
}

// completeOperatorSessionTx runs only after a pending login has verified
// both factors and spent the challenge. An opt-in from a client that may
// not keep a sign-in (schema.KeptSignInLifetimes), or with no device name,
// gets the ordinary operator session: keeping fails closed.
//
// Where password-only is allowed (the stored flag, read in this transaction)
// an enrolled operator is asked for the code at sign-in only, and otherwise
// signs in and stays signed in as a member does (issue #3093): the sign-in
// earns a member's renewable credential (issueSignInCredentialTx) on every
// client, kept or not, with no operator bounds and no recent-auth proof,
// which nothing there asks of an operator.
func completeOperatorSessionTx(ctx context.Context, tx execer, principalID int64, token string, keep KeepSignIn, disableKeep bool, now time.Time) (schema.CredentialV1, error) {
	if asMember, err := operatorsAsMembersTx(ctx, tx); err != nil {
		return schema.CredentialV1{}, err
	} else if asMember {
		return issueSignInCredentialTx(ctx, tx, principalID, token, now)
	}
	hard, idle, known := schema.KeptSignInLifetimes(keep.Client)
	if known && keep.Device != "" && !disableKeep {
		var enabled bool
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE((SELECT keep_operator_signin FROM server_mode WHERE id = 1), 1)").Scan(&enabled); err != nil {
			return schema.CredentialV1{}, fmt.Errorf("store: read kept operator sign-in policy: %w", err)
		}
		if enabled {
			return insertKeptOperatorSignInTx(ctx, tx, principalID, token, keep.Device,
				time.Duration(hard)*time.Second, time.Duration(idle)*time.Second, now)
		}
	}
	cred, err := insertOperatorSessionTx(ctx, tx, principalID, token, now)
	if err != nil {
		return schema.CredentialV1{}, err
	}
	// The password and the code just verified are the recent proof
	// (design §5.3, issue #1033), on this session alone, made now: it
	// slides from here as any proof does (ADR-012 step-up amendment, item 3).
	if err := setRecentAuthTx(ctx, tx, cred.ID, now); err != nil {
		return schema.CredentialV1{}, err
	}
	return cred, nil
}

// insertKeptOperatorSignInTx mints a kept sign-in with the client's bounds,
// stored on the row at mint: the hard deadline as expires_at and the idle
// span as idle_ms. Every use reads both from the row (resolveCredential,
// CredentialLive, renewKeptOperatorSignIn), so the bounds a sign-in was
// minted with are the ones enforced for its life.
func insertKeptOperatorSignInTx(ctx context.Context, tx execer, principalID int64, token, device string, hardSpan, idle time.Duration, now time.Time) (schema.CredentialV1, error) {
	hard := now.Add(hardSpan)
	cred, err := insertCredentialTx(ctx, tx, principalID, keptOperatorSignInLabel, token, now, &hard, 0, principalID, madeBySelf, madeWithNothing())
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

// keptMintDetail is the credential_created detail of a kept sign-in: the
// credential, its label, the client that kept it and the device name, never
// the token (ADR-012 phone amendment, item 1). The client is one of
// schema.KeptSignInLifetimes's values and the device name passed
// schema.ValidateDisplayName, and it is quoted besides.
func keptMintDetail(id int64, client, device string) string {
	return fmt.Sprintf("%s client=%s device=%q", credentialDetail(id, keptOperatorSignInLabel), client, device)
}

// renewKeptOperatorSignIn moves the idle deadline on use, in steps
// (keptActivityStep): a use within a step of the recorded one writes nothing,
// unless the day's audit is due. Once the idle deadline meets the hard
// deadline further use cannot extend it. Each day's audit and the renewal it
// records commit together. What is due is read from the row as the caller
// resolved it, only to spare the write: the UPDATE has its own conditions.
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
	if !audit && ms-last < min(keptActivityStep.Milliseconds(), idle.idleMs.Int64/guestActivityDivisor) {
		return nil
	}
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
		_, err := s.execWrite(ctx, update, ms, credID, ms, ms, ms)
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
