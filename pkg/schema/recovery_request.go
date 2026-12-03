package schema

import (
	"errors"
	"unicode"
	"unicode/utf8"
)

const (
	// ErrorCodeRecoveryRequestNotFound (HTTP 404) covers missing and closed
	// requests, and requests whose target is no longer eligible for issuance.
	ErrorCodeRecoveryRequestNotFound = "recovery_request_not_found"

	MaxRecoveryInstructionsBytes  = 2048
	RecoveryRequestAcknowledgment = "If the account exists, the operator has been asked."
	OperatorRecoveryInstructions  = "Operators can recover on the server host with conchd operator recover."
)

// RequestPasswordRecoveryV1 is the anonymous POST /v1/password/recovery/requests body.
type RequestPasswordRecoveryV1 struct {
	Name string `json:"name"`
}

func (r RequestPasswordRecoveryV1) Validate() error { return validateLoginName(r.Name) }

// RequestPasswordRecoveryResponseV1 is the same 202 for every admitted
// request, regardless of whether the server could queue it.
type RequestPasswordRecoveryResponseV1 struct {
	Message string `json:"message"`
}

// RecoveryInstructionsV1 is the public GET /v1/password/recovery/instructions
// response. Both fields are plain text and independent of any account name.
type RecoveryInstructionsV1 struct {
	Instructions string `json:"instructions"`
	OperatorHelp string `json:"operator_help"`
}

// PutRecoveryInstructionsRequestV1 sets or clears the public instructions.
// An empty string clears them.
type PutRecoveryInstructionsRequestV1 struct {
	Instructions string `json:"instructions"`
}

func (r PutRecoveryInstructionsRequestV1) Validate() error {
	if !utf8.ValidString(r.Instructions) || len(r.Instructions) > MaxRecoveryInstructionsBytes {
		return errors.New("schema: recovery instructions must be valid UTF-8 and at most 2048 bytes")
	}
	for _, c := range r.Instructions {
		if unicode.IsControl(c) && c != '\n' && c != '\r' && c != '\t' {
			return errors.New("schema: recovery instructions must be plain text")
		}
	}
	return nil
}

// RecoveryRequestV1 is one pending request. It contains no recovery factor.
type RecoveryRequestV1 struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	At      Timestamp `json:"at"`
	Address string    `json:"address"`
}

// ListRecoveryRequestsResponseV1 lists pending requests, oldest first.
type ListRecoveryRequestsResponseV1 struct {
	Requests []RecoveryRequestV1 `json:"requests"`
}

// RecoveryResetHandoffV1 is returned to an AI administrator after its issue
// action is approved and run. An operator completes the handoff with
// POST /v1/password/recovery/requests/{request_id}/issue?approval_id={approval_id}.
type RecoveryResetHandoffV1 struct {
	RequestID  int64 `json:"request_id"`
	ApprovalID int64 `json:"approval_id"`
}
