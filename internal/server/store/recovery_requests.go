package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

const (
	recoveryInstructionsSetting      = "password_recovery_instructions"
	AuditRecoveryRequestReceived     = "recovery_request_received"
	AuditRecoveryRequestIssued       = "recovery_request_issued"
	AuditRecoveryRequestHandoff      = "recovery_request_handoff"
	AuditRecoveryRequestDismissed    = "recovery_request_dismissed"
	AuditRecoveryRequestsListed      = "recovery_requests_listed"
	AuditRecoveryInstructionsUpdated = "recovery_instructions_updated"
)

func recoveryRequestSubject(id int64) string { return fmt.Sprintf("recovery_request:%d", id) }

// RecoveryRequestResult is the outcome of an admitted submission.
type RecoveryRequestResult int

const (
	RecoveryRequestIgnored RecoveryRequestResult = iota
	RecoveryRequestAlreadyOpen
	RecoveryRequestQueued
)

// RecordRecoveryRequest uses the sign-in name lookup, including its legacy
// spelling rules. A request, its audit row, and the operator notices commit
// together. The anonymous audit decision carries no submitted name or address.
func (s *Store) RecordRecoveryRequest(ctx context.Context, name, address string, now time.Time) (RecoveryRequestResult, error) {
	result := RecoveryRequestIgnored
	err := s.withImmediateTx(ctx, func(tx execer) error {
		candidate, found, err := loginCandidate(ctx, tx, name)
		if err != nil {
			return err
		}
		p := candidate.Principal
		if !found || p.Kind != PrincipalHuman || p.Role != RoleMember || p.guestTarget() || p.DisabledAt != nil || p.HiddenAt != nil {
			return nil
		}
		var id int64
		switch err := tx.QueryRowContext(ctx,
			`INSERT INTO password_recovery_requests (principal_id, address, created_at)
			 SELECT ?, ?, ? WHERE NOT EXISTS (
			    SELECT 1 FROM password_recovery_requests WHERE principal_id = ? AND closed_at IS NULL
			 ) RETURNING id`, p.ID, address, now.UnixMilli(), p.ID).Scan(&id); {
		case errors.Is(err, sql.ErrNoRows):
			result = RecoveryRequestAlreadyOpen
			return nil
		case err != nil:
			return fmt.Errorf("store: record recovery request: %w", err)
		}
		if err := noticeRecoveryRequestTx(ctx, tx, id, now); err != nil {
			return err
		}
		result = RecoveryRequestQueued
		return appendAuditEventTx(ctx, tx, "anonymous", AuditRecoveryRequestReceived, recoveryRequestSubject(id), "decision=queued", now)
	})
	if err != nil {
		return RecoveryRequestIgnored, err
	}
	return result, nil
}

func noticeRecoveryRequestTx(ctx context.Context, tx execer, requestID int64, now time.Time) error {
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return err
	}
	// All eligible operators share the same permission column, with owners
	// holding every permission. Use the same role and dependency checks.
	opHolds := principalHolds(Principal{Kind: PrincipalHuman, Role: RoleOperator}, d, schema.PermActAsMembers)
	_, err = tx.ExecContext(ctx,
		`INSERT INTO account_notices (principal_id, kind, by_name, at, recovery_request_id)
		 SELECT id, ?, '', ?, ? FROM principals
		 WHERE kind = 'human' AND role = 'operator' AND disabled_at IS NULL AND hidden_at IS NULL
		   AND (owner = 1 OR ?) AND NOT EXISTS (
		      SELECT 1 FROM guest_visits g WHERE g.principal_id = principals.id AND g.state IN ('active', 'ended')
		   )`,
		string(schema.AccountNoticeKindRecoveryRequested), now.UnixMilli(), requestID, opHolds)
	if err != nil {
		return fmt.Errorf("store: notify operators of recovery request: %w", err)
	}
	return nil
}

// ListRecoveryRequests reads the operator queue. The only alternate grant
// is an AI administrator running a claimed, approved list action.
func (s *Store) ListRecoveryRequests(ctx context.Context, actor string, callerID, credentialID, approvalID int64, now time.Time) ([]schema.RecoveryRequestV1, error) {
	out := []schema.RecoveryRequestV1{}
	err := s.withImmediateTx(ctx, func(tx execer) error {
		if approvalID == 0 {
			if err := requirePermissionTx(ctx, tx, callerID, schema.PermActAsMembers); err != nil {
				return err
			}
		} else if err := approvedRecoveryActionTx(ctx, tx, callerID, approvalID, schema.AdminActionListRecoveryRequests, 0); err != nil {
			return err
		}
		if err := requireRecoveryCredentialTx(ctx, tx, callerID, credentialID, now, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT r.id, p.name, r.created_at, r.address
			 FROM password_recovery_requests r JOIN principals p ON p.id = r.principal_id
			 WHERE r.closed_at IS NULL ORDER BY r.id`)
		if err != nil {
			return fmt.Errorf("store: list recovery requests: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var request schema.RecoveryRequestV1
			var at int64
			if err := rows.Scan(&request.ID, &request.Name, &at, &request.Address); err != nil {
				return fmt.Errorf("store: scan recovery request: %w", err)
			}
			request.At = schema.NewTimestamp(time.UnixMilli(at))
			out = append(out, request)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, actor, AuditRecoveryRequestsListed, "recovery_requests", "", now)
	})
	return out, err
}

// IssueRecoveryResetLink checks the operator's credential and its proof,
// issues the ordinary reset link and closes the request in one transaction.
func (s *Store) IssueRecoveryResetLink(ctx context.Context, actor string, callerID, credentialID, requestID, approvalID int64, now time.Time) (schema.CreateSignInLinkResponseV1, error) {
	now = now.Truncate(time.Millisecond)
	var out schema.CreateSignInLinkResponseV1
	err := s.withImmediateTx(ctx, func(tx execer) error {
		if err := requirePermissionTx(ctx, tx, callerID, schema.PermActAsMembers); err != nil {
			return err
		}
		if err := requireRecoveryCredentialTx(ctx, tx, callerID, credentialID, now, true); err != nil {
			return err
		}
		detail := ""
		if approvalID != 0 {
			if err := approvedRecoveryActionTx(ctx, tx, 0, approvalID, schema.AdminActionIssueRecoveryResetLink, requestID); err != nil {
				return err
			}
			detail = fmt.Sprintf(" approval=%d", approvalID)
		}
		principalID, err := pendingRecoveryTargetTx(ctx, tx, requestID)
		if err != nil {
			return err
		}
		req := schema.CreateSignInLinkRequestV1{Purpose: schema.SignInLinkPurposeReset}
		out, err = createSignInLinkTx(ctx, tx, actor, callerID, principalID, req, now, false)
		switch {
		case errors.Is(err, ErrPrincipalNotFound), errors.Is(err, ErrPrincipalDisabled),
			errors.Is(err, ErrPrincipalHidden), errors.Is(err, ErrSignInLinkTarget):
			return ErrNotFound
		case err != nil:
			return err
		}
		return closeRecoveryRequestTx(ctx, tx, actor, requestID, AuditRecoveryRequestIssued,
			fmt.Sprintf("sign_in_link=%d%s", out.SignInLink.ID, detail), now)
	})
	if err != nil {
		return schema.CreateSignInLinkResponseV1{}, err
	}
	return out, nil
}

// PrepareRecoveryResetHandoff checks an approved agent action and returns
// control to a human operator. It never creates or reads a reset token.
func (s *Store) PrepareRecoveryResetHandoff(ctx context.Context, actor string, callerID, credentialID, approvalID, requestID int64, now time.Time) error {
	return s.withImmediateTx(ctx, func(tx execer) error {
		if err := approvedRecoveryActionTx(ctx, tx, callerID, approvalID, schema.AdminActionIssueRecoveryResetLink, requestID); err != nil {
			return err
		}
		if err := requireRecoveryCredentialTx(ctx, tx, callerID, credentialID, now, false); err != nil {
			return err
		}
		if _, err := pendingRecoveryTargetTx(ctx, tx, requestID); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, actor, AuditRecoveryRequestHandoff, recoveryRequestSubject(requestID),
			fmt.Sprintf("approval=%d", approvalID), now)
	})
}

func pendingRecoveryTargetTx(ctx context.Context, tx execer, requestID int64) (int64, error) {
	var principalID int64
	switch err := tx.QueryRowContext(ctx,
		`SELECT principal_id FROM password_recovery_requests WHERE id = ? AND closed_at IS NULL`, requestID).Scan(&principalID); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, ErrNotFound
	case err != nil:
		return 0, fmt.Errorf("store: read recovery request: %w", err)
	}
	return principalID, nil
}

// approvedRecoveryActionTx binds an approved and claimed action to its
// agent and exact target. An operator completing a handoff passes agentID
// zero and must present a handoff that the agent has already run.
func approvedRecoveryActionTx(ctx context.Context, tx execer, agentID, approvalID int64, action schema.AdminAction, requestID int64) error {
	if agentID != 0 {
		if !adminDispatched(ctx) {
			return ErrNotFound
		}
		if err := requirePermissionTx(ctx, tx, agentID, schema.PermManageMembers); err != nil {
			return err
		}
	}
	var payload []byte
	err := tx.QueryRowContext(ctx, `SELECT a.payload_json FROM admin_actions x
		JOIN approvals a ON a.id = x.approval_id
		JOIN approval_resolutions r ON r.approval_id = a.id
		WHERE x.approval_id = ? AND x.action = ? AND x.claimed_at IS NOT NULL
		  AND a.requester_id = x.agent_id AND a.payload_schema = ? AND r.outcome = ?
		  AND ((? > 0 AND x.agent_id = ?) OR (? = 0 AND x.http_status = ?))`,
		approvalID, action, schema.AdminActionV1Name, schema.OutcomeApproved,
		agentID, agentID, agentID, http.StatusAccepted).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read approved recovery action: %w", err)
	}
	var stored schema.AdminActionV1
	if err := json.Unmarshal(payload, &stored); err != nil || stored.Action != action {
		return ErrNotFound
	}
	if requestID > 0 && (stored.Target == nil || stored.Target.Kind != schema.AdminTargetRecoveryRequest || stored.Target.ID != requestID) {
		return ErrNotFound
	}
	return nil
}

func requireRecoveryCredentialTx(ctx context.Context, tx execer, callerID, credentialID int64, now time.Time, recent bool) error {
	cred, err := callerCredentialTx(ctx, tx, callerID, credentialID, now)
	if err != nil {
		return err
	}
	if cred.scope != schema.CredentialScopeFull {
		return ErrLoginStale
	}
	if !recent || !cred.session {
		return nil
	}
	// Where password-only is allowed the route asks no proof, as the
	// recent-auth gate before it does not (issue #3093); the stored flag is
	// read in this transaction.
	if asMembers, err := operatorsAsMembersTx(ctx, tx); err != nil {
		return err
	} else if asMembers {
		return nil
	}
	owner, _, stands, err := recentAuthTx(ctx, tx, credentialID, now)
	if err != nil {
		return err
	}
	if owner != callerID || !stands {
		return ErrReauthRequired
	}
	return nil
}

func (s *Store) DismissRecoveryRequest(ctx context.Context, actor string, callerID, credentialID, requestID int64, now time.Time) error {
	return s.withImmediateTx(ctx, func(tx execer) error {
		if err := requirePermissionTx(ctx, tx, callerID, schema.PermActAsMembers); err != nil {
			return err
		}
		if err := requireRecoveryCredentialTx(ctx, tx, callerID, credentialID, now, false); err != nil {
			return err
		}
		return closeRecoveryRequestTx(ctx, tx, actor, requestID, AuditRecoveryRequestDismissed, "", now)
	})
}

func closeRecoveryRequestTx(ctx context.Context, tx execer, actor string, id int64, action, detail string, now time.Time) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE password_recovery_requests SET closed_at = ? WHERE id = ? AND closed_at IS NULL`, now.UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("store: close recovery request: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE account_notices SET dismissed_at = ? WHERE recovery_request_id = ? AND dismissed_at IS NULL`,
		now.UnixMilli(), id); err != nil {
		return fmt.Errorf("store: resolve recovery request notices: %w", err)
	}
	return appendAuditEventTx(ctx, tx, actor, action, recoveryRequestSubject(id), detail, now)
}

func (s *Store) RecoveryInstructions(ctx context.Context) (string, error) {
	var instructions string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM server_settings WHERE key = ?", recoveryInstructionsSetting).Scan(&instructions)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return instructions, err
}

func (s *Store) PutRecoveryInstructions(ctx context.Context, actor string, callerID, credentialID int64, req schema.PutRecoveryInstructionsRequestV1, now time.Time) error {
	if err := req.Validate(); err != nil {
		return err
	}
	return s.withImmediateTx(ctx, func(tx execer) error {
		if err := requirePermissionTx(ctx, tx, callerID, schema.PermChangeServerSettings); err != nil {
			return err
		}
		if err := requireRecoveryCredentialTx(ctx, tx, callerID, credentialID, now, true); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO server_settings (key, value, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			recoveryInstructionsSetting, req.Instructions, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: write recovery instructions: %w", err)
		}
		return appendAuditEventTx(ctx, tx, actor, AuditRecoveryInstructionsUpdated, "recovery_instructions", "", now)
	})
}
