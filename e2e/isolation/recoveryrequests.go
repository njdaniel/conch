package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

const (
	recoveryRequestsPath = "/v1/password/recovery/requests"
	recoveryHelpPath     = "/v1/password/recovery/instructions"
	passwordResetPath    = "/v1/password/reset"
	recoveryInstructions = "Contact the operator through your community’s usual support channel."
)

var unauthenticated = answer{http.StatusUnauthorized, "unauthenticated"}

// Recovery submissions give the same acknowledgment for an A member
// and an unknown name. Only an operator can reach the queue.
func recoveryPublicRows(pick func(*world) subject) []row {
	return []row{
		{route: "POST " + recoveryRequestsPath, what: "requests password recovery", pick: pick, own: true,
			probe: func(w *world, s subject) probe {
				if s.name == w.ghost().name {
					// The per-name allowance is shared by all callers.
					s.name = fmt.Sprintf("%s-request-%d", s.name, w.prober.id)
				}
				return post(recoveryRequestsPath, schema.RequestPasswordRecoveryV1{Name: s.name})
			},
			inspect: func(_ *world, _ api, body []byte) error { return checkRecoveryAcknowledgment(body) }},
		{route: "GET " + recoveryHelpPath, what: "reads the public recovery instructions", own: true,
			probe: func(*world, subject) probe { return get(recoveryHelpPath) },
			inspect: func(_ *world, _ api, body []byte) error {
				want := schema.RecoveryInstructionsV1{Instructions: recoveryInstructions, OperatorHelp: schema.OperatorRecoveryInstructions}
				if !bytes.Equal(bytes.TrimSpace(body), mustJSON(want)) {
					return fmt.Errorf("the public instructions differ from the configured instructions and operator help")
				}
				return nil
			}},
	}
}

func recoveryQueueRows(want answer) []row {
	pending := func(w *world) subject { return subject{id: w.recoveryRequest} }
	return []row{
		{route: "GET " + recoveryRequestsPath, what: "lists pending recovery requests", want: want,
			probe: func(*world, subject) probe { return get(recoveryRequestsPath) }},
		{route: "POST " + recoveryRequestsPath + "/{id}/issue", what: "tries to issue a recovery reset link", pick: pending, want: want,
			probe: func(_ *world, s subject) probe { return post(recoveryRequestsPath+"/"+id(s.id)+"/issue", nil) }},
		{route: "DELETE " + recoveryRequestsPath + "/{id}", what: "tries to dismiss a recovery request", pick: pending, want: want,
			probe: func(_ *world, s subject) probe { return del(recoveryRequestsPath + "/" + id(s.id)) }},
		{route: "PUT " + recoveryHelpPath, what: "tries to set the public recovery instructions", want: want,
			probe: func(*world, subject) probe { return put(recoveryHelpPath, schema.PutRecoveryInstructionsRequestV1{}) }},
	}
}

func invalidResetLinkRow() row {
	return row{route: "POST " + passwordResetPath, what: "resets an A member's password with A's sign-in link", pick: aSignInCode,
		want: answer{http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid},
		probe: func(_ *world, s subject) probe {
			return post(passwordResetPath, schema.ResetPasswordRequestV1{Code: s.name, Password: proberPassword})
		}}
}

func checkRecoveryAcknowledgment(body []byte) error {
	want := schema.RequestPasswordRecoveryResponseV1{Message: schema.RecoveryRequestAcknowledgment}
	if !bytes.Equal(bytes.TrimSpace(body), mustJSON(want)) {
		return fmt.Errorf("the response differs from the generic acknowledgment")
	}
	return nil
}

func (w *world) submitRecovery(a api, name string) error {
	got, err := w.send(a, post(recoveryRequestsPath, schema.RequestPasswordRecoveryV1{Name: name}))
	if err != nil {
		return err
	}
	return checkRecoverySubmission(got)
}

func checkRecoverySubmission(got result) error {
	if got.status != http.StatusAccepted || got.header.Get("Cache-Control") != "no-store" {
		return fmt.Errorf("recovery submission returned status %d and cache control %q", got.status, got.header.Get("Cache-Control"))
	}
	return checkRecoveryAcknowledgment(got.body)
}

func pendingRecovery(a api, name string) (schema.RecoveryRequestV1, error) {
	var queue schema.ListRecoveryRequestsResponseV1
	if err := a.call(http.MethodGet, recoveryRequestsPath, nil, &queue); err != nil {
		return schema.RecoveryRequestV1{}, err
	}
	for _, request := range queue.Requests {
		if request.Name == name {
			return request, nil
		}
	}
	return schema.RecoveryRequestV1{}, nil
}

func (w *world) checkOperatorRecoveryRequest(name string) error {
	if err := w.submitRecovery(w.newcomer("the operator at Forgot password"), name); err != nil {
		return err
	}
	request, err := pendingRecovery(w.op, name)
	if err != nil {
		return err
	}
	if request.ID != 0 {
		return fmt.Errorf("the operator's submission entered the recovery queue")
	}
	w.h.say("ok   Forgot password: the operator's own name received the generic acknowledgment and stayed out of the queue")
	return nil
}

func (w *world) seedRecoveryQueue() error {
	if err := w.op.call(http.MethodPut, recoveryHelpPath, schema.PutRecoveryInstructionsRequestV1{Instructions: recoveryInstructions}, nil); err != nil {
		return err
	}
	caller := w.newcomer("a member requesting recovery")
	name := aMemberName(w).name
	if err := w.submitRecovery(caller, name); err != nil {
		return err
	}
	request, err := pendingRecovery(w.op, name)
	if err != nil {
		return err
	}
	if request.ID == 0 || request.Address != caller.addr {
		return fmt.Errorf("the recovery request is missing or carries the wrong address")
	}
	w.recoveryRequest = request.ID
	return nil
}

func (w *world) dismissRecoveryFixture() error {
	if err := w.op.call(http.MethodDelete, recoveryRequestsPath+"/"+id(w.recoveryRequest), nil, nil); err != nil {
		return err
	}
	request, err := pendingRecovery(w.op, aMemberName(w).name)
	if err != nil {
		return err
	}
	if request.ID != 0 {
		return fmt.Errorf("the dismissed recovery request is still pending")
	}
	return nil
}

// queueResetLink supplies the existing reset race with a member's
// operator-assisted link.
func (w *world) queueResetLink(name string, principalID int64) (schema.CreateSignInLinkResponseV1, error) {
	var reset schema.CreateSignInLinkResponseV1
	if err := w.submitRecovery(w.newcomer("the member at Forgot password"), name); err != nil {
		return reset, err
	}
	request, err := pendingRecovery(w.op, name)
	if err != nil {
		return reset, err
	}
	if request.ID == 0 {
		return reset, fmt.Errorf("the member's recovery request did not reach the operator")
	}
	if err := w.op.call(http.MethodPost, recoveryRequestsPath+"/"+id(request.ID)+"/issue", nil, &reset); err != nil {
		return reset, err
	}
	w.h.secret("the queue-issued reset link secret", reset.Code)
	if reset.Code == "" || reset.SignInLink.PrincipalID != principalID || reset.SignInLink.Purpose != schema.SignInLinkPurposeReset {
		return reset, fmt.Errorf("the queue did not issue a reset link for the requesting member")
	}
	request, err = pendingRecovery(w.op, name)
	if err != nil {
		return reset, err
	}
	if request.ID != 0 {
		return reset, fmt.Errorf("issuing the reset link left the request pending")
	}
	return reset, nil
}

func credentialManagementRefusals(want answer) []row {
	return []row{
		{route: "POST /v1/credentials/{credential_id}/rotate", what: "rotates an A member's credential", pick: aFixedCredential, want: want,
			probe: func(_ *world, s subject) probe { return post("/v1/credentials/"+id(s.id)+"/rotate", nil) }},
		{route: "POST /v1/credentials/{credential_id}/renew", what: "renews an A member's credential", pick: aFixedCredential, want: want,
			probe: func(_ *world, s subject) probe {
				return post("/v1/credentials/"+id(s.id)+"/renew", schema.RenewCredentialRequestV1{ExpiresAt: schema.NewTimestamp(time.Now().Add(time.Hour))})
			}},
	}
}

func (w *world) checkDeadRecovery(m *member) error {
	rows := slices.Concat(recoveryQueueRows(unauthenticated), recoveryPublicRows(func(*world) subject { return subject{name: m.name} }),
		credentialManagementRefusals(unauthenticated), []row{invalidResetLinkRow()})
	_, err := w.runMatrix(m, rows)
	return err
}

func (w *world) queueRecoveryHandoff(name string) (schema.RecoveryRequestV1, error) {
	request, err := pendingRecovery(w.op, name)
	if err != nil {
		return request, err
	}
	if request.ID != 0 {
		return request, fmt.Errorf("member %q already has open recovery request %d before submission", name, request.ID)
	}

	caller := w.newcomer("the member requesting an AI-admin handoff")
	sent := time.Now().Truncate(time.Millisecond)
	status, body, header, err := caller.request(http.MethodPost, recoveryRequestsPath, "application/json",
		mustJSON(schema.RequestPasswordRecoveryV1{Name: name}))
	if err != nil {
		return request, err
	}
	if status == http.StatusTooManyRequests {
		limit := w.recoveryRequestAuditDetail("recovery_request_rate_limited", "POST "+recoveryRequestsPath, sent)
		return request, fmt.Errorf("recovery request for %q from %s was rate limited (HTTP 429, Retry-After %q, %s)",
			name, caller.addr, header.Get("Retry-After"), limit)
	}
	if err := checkRecoverySubmission(result{status: status, body: body, header: header}); err != nil {
		return request, err
	}
	request, err = pendingRecovery(w.op, name)
	if err != nil {
		return request, err
	}
	if request.ID == 0 {
		refused := w.recoveryRequestAuditDetail("recovery_request_refused", "POST "+recoveryRequestsPath, sent)
		ignored := w.recoveryRequestAuditDetail(store.AuditRecoveryRequestReceived, "recovery_requests", sent)
		return request, fmt.Errorf("member %q had no open request before submission from %s, and the queue still has none after the generic HTTP 202 acknowledgment (audit: %s, %s)",
			name, caller.addr, refused, ignored)
	}
	if request.Address != caller.addr {
		return request, fmt.Errorf("recovery request %d for %q has address %s, want %s", request.ID, name, request.Address, caller.addr)
	}
	return request, nil
}

func (w *world) recoveryRequestAuditDetail(action, subject string, sent time.Time) string {
	events, err := w.auditRows(action)
	if err != nil {
		return fmt.Sprintf("reading %s audit: %v", action, err)
	}
	for _, event := range slices.Backward(events) {
		if event.Subject == subject && !event.CreatedAt.Time().Before(sent) {
			return event.Detail
		}
	}
	return "no new " + action + " audit entry"
}

func (w *world) checkAIAdminRecoveryHandoff(admin *member, channel string) error {
	// Earlier rows spend A's per-name allowances and disable A's members.
	target, err := w.joinAccount(w.bName("recovery-handoff"))
	if err != nil {
		return fmt.Errorf("create the recovery handoff member: %w", err)
	}
	request, err := w.queueRecoveryHandoff(target.name)
	if err != nil {
		return err
	}
	var owner schema.WhoAmIResponseV1
	if err := w.op.call(http.MethodGet, "/v1/whoami", nil, &owner); err != nil {
		return err
	}
	seat := "/v1/channels/" + url.PathEscape(channel) + "/members/" + id(owner.ID)
	if err := w.op.call(http.MethodPut, seat, schema.PutChannelMemberRequestV1{CanDecide: ptr(true)}, nil); err != nil {
		return err
	}

	var pending schema.AdminActionResultV1
	if err := admin.api.call(http.MethodPost, "/v1/admin/actions", schema.SubmitAdminActionRequestV1{
		Action: schema.AdminActionIssueRecoveryResetLink,
		Target: &schema.AdminTargetV1{Kind: schema.AdminTargetRecoveryRequest, ID: request.ID},
	}, &pending); err != nil {
		return err
	}
	if pending.Status != schema.AdminActionPendingApproval || pending.ApprovalID <= 0 || pending.Approval == nil {
		return fmt.Errorf("the handoff did not request approval")
	}
	approvalID := id(pending.ApprovalID)
	runPath := "/v1/admin/actions/" + approvalID + "/run"
	if err := refusedAs(admin.api, http.MethodPost, runPath, nil,
		answer{http.StatusConflict, schema.ErrorCodeApprovalNotApproved}, "the AI admin runs the handoff before approval"); err != nil {
		return err
	}
	if err := w.awaitNtfy("Approval requested: "+pending.Approval.Title, 1); err != nil {
		return err
	}
	resolvedTitle := "Approval resolved: " + pending.Approval.Title
	wantResolved := w.d.ntfy.mentioning(resolvedTitle) + 1
	decision := schema.CastDecisionRequestV1{OptionID: "run", Reason: "Approve the recovery reset link handoff"}
	if err := w.op.call(http.MethodPost, "/v1/approvals/"+approvalID+"/decisions", decision, nil); err != nil {
		return err
	}
	if err := w.awaitNtfy(resolvedTitle, wantResolved); err != nil {
		return err
	}

	var ran schema.AdminActionResultV1
	if err := admin.api.call(http.MethodPost, runPath, nil, &ran); err != nil {
		return err
	}
	var handoff schema.RecoveryResetHandoffV1
	dec := json.NewDecoder(bytes.NewReader(ran.Result))
	dec.DisallowUnknownFields()
	if ran.Status != schema.AdminActionRan || ran.HTTPStatus != http.StatusAccepted ||
		dec.Decode(&handoff) != nil || handoff.RequestID != request.ID || handoff.ApprovalID != pending.ApprovalID {
		return fmt.Errorf("the AI admin did not receive just the approved handoff identifiers")
	}
	finish := recoveryRequestsPath + "/" + id(handoff.RequestID) + "/issue?approval_id=" + id(handoff.ApprovalID)
	if err := refusedAs(admin.api, http.MethodPost, finish, nil, operatorOnly, "the AI admin completes the handoff"); err != nil {
		return err
	}
	var reset schema.CreateSignInLinkResponseV1
	if err := w.op.call(http.MethodPost, finish, nil, &reset); err != nil {
		return err
	}
	w.h.secret("the approved handoff's reset link secret", reset.Code)
	if reset.Code == "" || reset.SignInLink.PrincipalID != target.id || reset.SignInLink.CreatedBy != owner.ID ||
		reset.SignInLink.Purpose != schema.SignInLinkPurposeReset {
		return fmt.Errorf("the operator did not receive a reset link for the requested member")
	}
	if err := refusedAs(w.op, http.MethodPost, finish, nil,
		answer{http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound}, "the operator replays the handoff"); err != nil {
		return err
	}
	if err := w.op.call(http.MethodDelete, "/v1/sign-in-links/"+id(reset.SignInLink.ID), nil, nil); err != nil {
		return err
	}
	if err := w.checkRecoveryHandoffAudit(pending.ApprovalID, request.ID, admin.id, owner.ID); err != nil {
		return err
	}
	w.h.say("ok   AI-admin recovery: the request and resolution reached ntfy; approval gave the agent only handoff identifiers; only the operator issued the reset link, once, and the audit recorded the chain")
	return nil
}

func (w *world) checkRecoveryHandoffAudit(approvalID, requestID, agentID, ownerID int64) error {
	approval := "approval:" + id(approvalID)
	request := "recovery_request:" + id(requestID)
	agent, owner := "principal:"+id(agentID), "principal:"+id(ownerID)
	var last int64
	for _, want := range []struct{ action, subject, actor string }{
		{store.AuditApprovalCreated, approval, agent},
		{store.AuditAdminActionRequested, approval, agent},
		{store.AuditDecisionCast, approval, owner},
		{store.AuditApprovalResolved, approval, "system"},
		{store.AuditRecoveryRequestHandoff, request, agent},
		{store.AuditAdminActionRan, approval, agent},
		{store.AuditRecoveryRequestIssued, request, owner},
	} {
		rows, err := w.auditRows(want.action)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(rows, func(e schema.AuditEventV1) bool {
			return e.ID > last && e.Subject == want.subject && e.Actor == want.actor
		})
		if i < 0 {
			return fmt.Errorf("the handoff audit is missing %s on %s in order", want.action, want.subject)
		}
		last = rows[i].ID
	}
	return nil
}
