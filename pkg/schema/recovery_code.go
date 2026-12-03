package schema

import "encoding/base64"

const (
	RecoveryCodeCount  = 10
	RecoveryCodeBytes  = 16
	RecoveryCodePrefix = "conch_recovery_"

	// ErrorCodeRecoveryCodeInvalid (HTTP 404) covers any refused recovery factor.
	ErrorCodeRecoveryCodeInvalid = "recovery_code_invalid"

	// AccountNoticeMakerSelfService identifies a reset initiated by the account holder.
	AccountNoticeMakerSelfService = "self-service"
)

// RecoveryCodeSetV1 is the one-time response to POST /v1/password/recovery/codes.
type RecoveryCodeSetV1 struct {
	Codes []string `json:"codes"`
}

// RecoveryCodeStatusV1 reports the size of the current set without its codes.
type RecoveryCodeStatusV1 struct {
	Remaining int `json:"remaining"`
}

// RedeemRecoveryCodeRequestV1 resets a password without signing in.
// Operators must supply TOTP from their enrolled authenticator.
type RedeemRecoveryCodeRequestV1 struct {
	Name     string `json:"name"`
	Code     string `json:"code"`
	Password string `json:"password"`
	TOTP     string `json:"totp,omitempty"`
}

// ValidRecoveryCode identifies the canonical encoding of a generated recovery code.
func ValidRecoveryCode(code string) bool {
	const size = (RecoveryCodeBytes*8 + 5) / 6
	if len(code) != len(RecoveryCodePrefix)+size || code[:len(RecoveryCodePrefix)] != RecoveryCodePrefix {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(code[len(RecoveryCodePrefix):])
	return err == nil && len(raw) == RecoveryCodeBytes
}

func (r RedeemRecoveryCodeRequestV1) ValidFactor() bool {
	return validateLoginName(r.Name) == nil && ValidRecoveryCode(r.Code) &&
		(r.TOTP == "" || ValidateTOTPCode(r.TOTP) == nil)
}
