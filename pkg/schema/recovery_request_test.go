package schema

import (
	"strings"
	"testing"
)

func TestRecoveryRequestFixtures(t *testing.T) {
	tests := []struct {
		file string
		new  func() any
	}{
		{"request-password-recovery-v1.json", func() any { return new(RequestPasswordRecoveryV1) }},
		{"request-password-recovery-response-v1.json", func() any { return new(RequestPasswordRecoveryResponseV1) }},
		{"recovery-instructions-v1.json", func() any { return new(RecoveryInstructionsV1) }},
		{"put-recovery-instructions-request-v1.json", func() any { return new(PutRecoveryInstructionsRequestV1) }},
		{"recovery-request-v1.json", func() any { return new(RecoveryRequestV1) }},
		{"recovery-reset-handoff-v1.json", func() any { return new(RecoveryResetHandoffV1) }},
		{"recovery-code-set-v1.json", func() any { return new(RecoveryCodeSetV1) }},
		{"recovery-code-status-v1.json", func() any { return new(RecoveryCodeStatusV1) }},
		{"redeem-recovery-code-request-v1.json", func() any { return new(RedeemRecoveryCodeRequestV1) }},
		{"account-notice-v1-recovery-code.json", func() any { return new(AccountNoticeV1) }},
		{"error-recovery-code-invalid.json", func() any { return new(Error) }},
		{"list-recovery-requests-response-v1.json", func() any { return new(ListRecoveryRequestsResponseV1) }},
		{"list-recovery-requests-response-v1-empty.json", func() any { return new(ListRecoveryRequestsResponseV1) }},
		{"error-recovery-request-not-found.json", func() any { return new(Error) }},
		{"account-notice-v1-recovery.json", func() any { return new(AccountNoticeV1) }},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) { assertGoldenFixture(t, tt.file, tt.new) })
	}
}

func TestRecoveryInstructionsValidation(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		valid      bool
	}{
		{"clear", "", true},
		{"multiple lines", "Contact support.\nOffice hours are 9–5.", true},
		{"literal angle brackets", "Contact <support>.", true},
		{"at byte limit", strings.Repeat("é", MaxRecoveryInstructionsBytes/2), true},
		{"over byte limit", strings.Repeat("é", MaxRecoveryInstructionsBytes/2) + "a", false},
		{"control character", "call\x1b", false},
		{"invalid UTF-8", "\xff", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := (PutRecoveryInstructionsRequestV1{Instructions: tt.text}).Validate(); (err == nil) != tt.valid {
				t.Errorf("Validate() = %v, valid = %t", err, tt.valid)
			}
		})
	}
}
