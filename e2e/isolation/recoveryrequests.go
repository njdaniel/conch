package main

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"time"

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
