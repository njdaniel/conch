package main

import (
	"fmt"
	"net/http"

	"github.com/njdaniel/conch/pkg/schema"
)

const recoveryCodesPath = "/v1/password/recovery/codes"

var invalidRecoveryCode = answer{http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid}

func recoveryCodeReadRefusal(want answer) row {
	return row{route: "GET " + recoveryCodesPath, what: "tries to read recovery code status", want: want,
		probe: func(*world, subject) probe { return get(recoveryCodesPath) }}
}

func recoveryCodeWriteRefusal(want answer) row {
	return row{route: "POST " + recoveryCodesPath, what: "tries to generate a recovery code set", want: want,
		probe: func(*world, subject) probe { return post(recoveryCodesPath, nil) }}
}

// aRecoveryCodeName spreads failed redemptions over A's other members: the
// sign-in row spends four failures of the first member's five-failure allowance,
// and each matrix run makes one redemption under its real name.
func aRecoveryCodeName(w *world) subject {
	target := w.a.people[1]
	if w.prober == w.b.people[2] || w.prober == w.b.agent || (w.p != nil && w.prober == w.p.ola) {
		target = w.a.people[2]
	}
	return subject{kind: "principal", name: target.name}
}

func recoveryCodeRefusalRow() row {
	return row{route: "POST " + recoveryCodesPath + "/redeem", what: "guesses a recovery code for an A member", pick: aRecoveryCodeName,
		want: invalidRecoveryCode,
		probe: func(w *world, s subject) probe {
			name := s.name
			if name == w.ghost().name {
				// Unknown names have the same five-failure allowance; each
				// prober's ghost must be a different one.
				name = fmt.Sprintf("%s-recovery-%d", name, w.prober.id)
			}
			return post(recoveryCodesPath+"/redeem", schema.RedeemRecoveryCodeRequestV1{
				Name: name, Code: schema.RecoveryCodePrefix + "AAAAAAAAAAAAAAAAAAAAAA", Password: proberPassword,
			})
		}}
}

func (w *world) makeRecoveryCodes(a api) ([]string, error) {
	var set schema.RecoveryCodeSetV1
	if err := a.call(http.MethodPost, recoveryCodesPath, nil, &set); err != nil {
		return nil, err
	}
	for _, code := range set.Codes {
		w.h.secret("a recovery code", code)
	}
	if len(set.Codes) != schema.RecoveryCodeCount {
		return nil, fmt.Errorf("generated %d recovery codes, wanted %d", len(set.Codes), schema.RecoveryCodeCount)
	}
	if err := recoveryCodeCount(a, len(set.Codes)); err != nil {
		return nil, err
	}
	return set.Codes, nil
}

func recoveryCodeCount(a api, want int) error {
	var status schema.RecoveryCodeStatusV1
	if err := a.call(http.MethodGet, recoveryCodesPath, nil, &status); err != nil {
		return err
	}
	if status.Remaining != want {
		return fmt.Errorf("recovery code status = %d, want %d", status.Remaining, want)
	}
	return nil
}

func (w *world) checkRecoveryCodeRefusal(a api, name, code, password string) error {
	req := schema.RedeemRecoveryCodeRequestV1{Name: name, Code: code, Password: password}
	got, err := w.send(a, post(recoveryCodesPath+"/redeem", req))
	if err != nil {
		return err
	}
	return checkRefusal(got, invalidRecoveryCode, asked{})
}

func checkRecoveryCodeDeadCredential(a api) error {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if err := refusedAs(a, method, recoveryCodesPath, nil, answer{http.StatusUnauthorized, "unauthenticated"},
			"a dead credential reaches recovery code settings"); err != nil {
			return err
		}
	}
	return nil
}

func (w *world) checkRecoveryCodesSurviveSignOut() error {
	m, err := w.joinAccount(w.bName("recovery-signout"))
	if err != nil {
		return err
	}
	if err := m.api.call(http.MethodPost, "/v1/reauth", schema.ReauthRequestV1{Password: joinPassword}, nil); err != nil {
		return err
	}
	codes, err := w.makeRecoveryCodes(m.api)
	if err != nil {
		return err
	}
	if err := m.api.call(http.MethodPost, "/v1/principals/"+id(m.id)+"/credentials/revoke-all", nil, nil); err != nil {
		return err
	}
	if err := w.dead("the member who signed out everywhere", m.token); err != nil {
		return err
	}
	var reset schema.PasswordUpdatedResponseV1
	page := w.newcomer("the member at recovery after Sign out everywhere")
	req := schema.RedeemRecoveryCodeRequestV1{Name: m.name, Code: codes[0], Password: resetPassword}
	if err := w.entryCall(page, recoveryCodesPath+"/redeem", req, &reset); err != nil {
		return err
	}
	w.h.secret("a credential returned by a recovery reset", reset.Token)
	if reset.Token != "" || reset.Credential != nil {
		return fmt.Errorf("a recovery code reset answered a credential")
	}
	_, err = w.signIn(page, m.name, m.id, resetPassword)
	return err
}

// storedRecoveryCodes requires that principal's recovery code set holds want
// codes in the server's database. Nobody can ask the API between a host
// recovery and the new setup, and a refused code does not tell: while the
// operator has no password every code is refused.
func (w *world) storedRecoveryCodes(principal int64, want int) error {
	n, err := w.underCount("SELECT COUNT(*) FROM password_recovery_codes WHERE principal_id = ?", principal)
	if err != nil {
		return err
	}
	if n != want {
		return fmt.Errorf("the server stores %d recovery codes for principal %d, want %d", n, principal, want)
	}
	return nil
}

// checkHostRecoveryCodes recovers the operator before on the host. The old
// password and recovery codes end with the command itself, and the setup
// token it prints is the way back in (issue #3175). req is the sign-in that
// worked until then.
func (w *world) checkHostRecoveryCodes(before *member, req schema.LoginRequestV1) error {
	codes, err := w.makeRecoveryCodes(before.api)
	if err != nil {
		return err
	}
	if err := w.storedRecoveryCodes(before.id, len(codes)); err != nil {
		return fmt.Errorf("before host recovery: %w", err)
	}
	token, err := w.d.hostCommand(w.h, "recover", "--data", w.d.dataDir, id(before.id))
	if err != nil {
		return err
	}
	if err := w.storedRecoveryCodes(before.id, 0); err != nil {
		return fmt.Errorf("after host recovery, before a new setup: %w", err)
	}
	oldPassword := func(when string) error {
		return refusedAs(w.newcomer("someone with the operator's old password, "+when), http.MethodPost, "/v1/login", req,
			answer{http.StatusUnauthorized, schema.ErrorCodeAuthFailed}, "the operator's old password, "+when)
	}
	if err := oldPassword("after host recovery, before a new setup"); err != nil {
		return err
	}
	if err := w.checkRecoveryCodeRefusal(w.newcomer("the operator's old recovery code"), before.name, codes[0], resetPassword); err != nil {
		return err
	}
	// Back in: a new password through the setup token. No authenticator is
	// enrolled, which this server leaves to the operator.
	if _, err := w.operatorSetPassword(w.newcomer("the operator's setup after host recovery"), token, operatorNewPassword); err != nil {
		return err
	}
	if err := oldPassword("after the new setup"); err != nil {
		return err
	}
	req.Password = operatorNewPassword
	after, err := w.operatorLogin(w.newcomer("the password-only operator after host recovery"), before.id, req, nil, "")
	if err != nil {
		return err
	}
	if err := recoveryCodeCount(after.api, 0); err != nil {
		return fmt.Errorf("after host recovery and a new setup: %w", err)
	}
	w.h.say("ok   host recovery: before a new setup the operator's recovery code set was empty, and the old password and an old code were refused; the setup token set a new password, which signed the operator in")
	return nil
}

func (w *world) checkDisabledRecoveryCodes() error {
	member, err := w.joinAccount(w.bName("recovery-check"))
	if err != nil {
		return err
	}
	if err := member.api.call(http.MethodPost, "/v1/reauth", schema.ReauthRequestV1{Password: joinPassword}, nil); err != nil {
		return err
	}
	codes, err := w.makeRecoveryCodes(member.api)
	if err != nil {
		return err
	}
	actAs, err := w.secondCredential(member)
	if err != nil {
		return err
	}
	ownSignInRequired := answer{http.StatusForbidden, schema.ErrorCodeOwnSignInRequired}
	if _, err := w.runMatrix(actAs, []row{recoveryCodeReadRefusal(ownSignInRequired), recoveryCodeWriteRefusal(ownSignInRequired)}); err != nil {
		return fmt.Errorf("a recovery code set accessed with an act-as credential: %w", err)
	}
	if err := w.op.call(http.MethodPost, fmt.Sprintf("/v1/principals/%d/disable", member.id), nil, nil); err != nil {
		return err
	}
	if err := checkRecoveryCodeDeadCredential(member.api); err != nil {
		return err
	}
	if err := w.checkRecoveryCodeRefusal(member.api, member.name, codes[0], resetPassword); err != nil {
		return err
	}
	if err := w.checkDeadRecovery(member); err != nil {
		return err
	}
	request, err := pendingRecovery(w.op, member.name)
	if err != nil {
		return err
	}
	if request.ID != 0 {
		return fmt.Errorf("the disabled account's submission entered the recovery queue")
	}
	return nil
}
