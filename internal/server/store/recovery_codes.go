package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

var (
	ErrRecoveryCodeInvalid = errors.New("store: recovery code refused")
	ErrRecoveryCodeSignIn  = errors.New("store: recovery codes require the account holder's own sign-in")
)

const AuditRecoveryCodesGenerated = "recovery_codes_generated"

// GenerateRecoveryCodes replaces the complete set after checking the proof
// and provenance of the exact credential making the write.
func (s *Store) GenerateRecoveryCodes(ctx context.Context, principalID, credentialID int64, now time.Time) (schema.RecoveryCodeSetV1, error) {
	codes := make([]string, schema.RecoveryCodeCount)
	for i := range codes {
		code, err := newOpaqueSecret(schema.RecoveryCodePrefix, schema.RecoveryCodeBytes)
		if err != nil {
			return schema.RecoveryCodeSetV1{}, err
		}
		codes[i] = code
	}

	err := s.withImmediateTx(ctx, func(tx execer) error {
		if _, err := passwordPrincipalTx(ctx, tx, principalID); err != nil {
			return err
		}
		cred, err := callerCredentialTx(ctx, tx, principalID, credentialID, now)
		if err != nil {
			return err
		}
		if cred.scope != schema.CredentialScopeFull || !cred.session {
			return ErrNotASession
		}
		maker, err := credentialSelfMadeTx(ctx, tx, credentialID, principalID)
		if err != nil {
			return err
		}
		if maker != madeBySelf {
			return ErrRecoveryCodeSignIn
		}
		owner, _, stands, err := recentAuthTx(ctx, tx, credentialID, now)
		if err != nil {
			return err
		}
		if owner != principalID || !stands {
			return ErrReauthRequired
		}
		if err := invalidateRecoveryCodesTx(ctx, tx, principalID); err != nil {
			return err
		}
		for _, code := range codes {
			if _, err := tx.ExecContext(ctx, "INSERT INTO password_recovery_codes (code_hash, principal_id) VALUES (?, ?)",
				hashCredentialToken(code), principalID); err != nil {
				return fmt.Errorf("store: insert recovery code: %w", err)
			}
		}
		actor := principalActor(principalID)
		return appendAuditEventTx(ctx, tx, actor, AuditRecoveryCodesGenerated, actor, "", now)
	})
	if err != nil {
		return schema.RecoveryCodeSetV1{}, err
	}
	return schema.RecoveryCodeSetV1{Codes: codes}, nil
}

func (s *Store) RecoveryCodeStatus(ctx context.Context, principalID int64) (schema.RecoveryCodeStatusV1, error) {
	var out schema.RecoveryCodeStatusV1
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM password_recovery_codes WHERE principal_id = ?", principalID).
		Scan(&out.Remaining); err != nil {
		return out, fmt.Errorf("store: count recovery codes: %w", err)
	}
	return out, nil
}

// Each row belongs to the account's current set. Removing every row both
// spends the presented code and invalidates its siblings on a reset.
func invalidateRecoveryCodesTx(ctx context.Context, tx execer, principalID int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM password_recovery_codes WHERE principal_id = ?", principalID); err != nil {
		return fmt.Errorf("store: invalidate recovery codes: %w", err)
	}
	return nil
}

// RecoveryCodeReset contains the presented factor and checks provided by the
// server. PasswordPolicy receives the actual account name, including when the
// submitted spelling matched through normalization.
type RecoveryCodeReset struct {
	Name, Code, Record string
	SecondFactor       func(principalID int64) TOTPCheck
	PasswordPolicy     func(name string) error
}

// CheckRecoveryCode verifies the recovery factors without spending them.
// The server calls it before hashing a new password. The reset transaction
// checks both factors again before it writes anything.
func (s *Store) CheckRecoveryCode(ctx context.Context, in RecoveryCodeReset) (Principal, error) {
	p, check, err := recoveryCodeTarget(ctx, s.db, in, hashCredentialToken(in.Code))
	if err != nil {
		return Principal{}, err
	}
	if check != nil {
		if _, err := checkTOTPStep(ctx, s.db, p.ID, check); err != nil {
			return Principal{}, err
		}
	}
	return p, nil
}

func recoveryCodeTarget(ctx context.Context, q execer, in RecoveryCodeReset, codeHash string) (Principal, TOTPCheck, error) {
	candidate, found, err := loginCandidate(ctx, q, in.Name)
	if err != nil {
		return Principal{}, nil, err
	}
	p := candidate.Principal
	var present int
	switch err := q.QueryRowContext(ctx,
		"SELECT 1 FROM password_recovery_codes WHERE code_hash = ? AND principal_id = ?", codeHash, p.ID).Scan(&present); {
	case errors.Is(err, sql.ErrNoRows):
		return Principal{}, nil, ErrRecoveryCodeInvalid
	case err != nil:
		return Principal{}, nil, fmt.Errorf("store: read recovery code: %w", err)
	}
	if !found || p.Kind != PrincipalHuman || p.guestTarget() || p.DisabledAt != nil || p.HiddenAt != nil || candidate.Record == "" {
		return Principal{}, nil, ErrRecoveryCodeInvalid
	}
	if p.Role == RoleOperator {
		if in.SecondFactor == nil {
			return Principal{}, nil, ErrSecondFactorRequired
		}
		check := in.SecondFactor(p.ID)
		if check == nil {
			return Principal{}, nil, ErrSecondFactorRequired
		}
		return p, check, nil
	}
	return p, nil, nil
}

func (s *Store) ResetPasswordWithRecoveryCode(ctx context.Context, in RecoveryCodeReset, now time.Time) (PasswordUpdate, error) {
	if in.PasswordPolicy == nil {
		return PasswordUpdate{}, ErrPasswordRecordInvalid
	}
	codeHash := hashCredentialToken(in.Code)
	return s.resetPassword(ctx, in.Record, now, func(tx execer, _ time.Time) (passwordResetFactor, error) {
		var factor passwordResetFactor
		p, check, err := recoveryCodeTarget(ctx, tx, in, codeHash)
		if err != nil {
			return factor, err
		}
		if check != nil {
			if err := consumeTOTPTx(ctx, tx, p.ID, check); err != nil {
				return factor, err
			}
		}
		if err := in.PasswordPolicy(p.Name); err != nil {
			return factor, err
		}
		return passwordResetFactor{
			principalID: p.ID, actor: schema.AccountNoticeMakerSelfService,
			auditDetail: "method=recovery_code", noticeKind: schema.AccountNoticeKindPasswordResetWithRecoveryCode,
		}, nil
	})
}
