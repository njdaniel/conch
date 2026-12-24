package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

const (
	recoveryCodesPath   = "/v1/password/recovery/codes"
	unknownRecoveryCode = schema.RecoveryCodePrefix + "AAAAAAAAAAAAAAAAAAAAAA"
)

func generateRecoveryCodes(t *testing.T, f *loginFixture, token string) []string {
	t.Helper()
	rec := f.send(t, http.MethodPost, recoveryCodesPath, token, "", "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("generation status = %d, cache = %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	codes := decodeBody[schema.RecoveryCodeSetV1](t, rec).Codes
	if len(codes) != schema.RecoveryCodeCount {
		t.Fatalf("generated %d codes", len(codes))
	}
	return codes
}

func redeemRecoveryCode(t *testing.T, f *loginFixture, req schema.RedeemRecoveryCodeRequestV1, addr string) *httptest.ResponseRecorder {
	t.Helper()
	return f.send(t, http.MethodPost, recoveryCodesPath+"/redeem", "", inviteJSON(t, req), addr)
}

func assertRecoveryCount(t *testing.T, f *loginFixture, token string, want int) {
	t.Helper()
	rec := f.send(t, http.MethodGet, recoveryCodesPath, token, "", "")
	if rec.Code != http.StatusOK || rec.Body.String() != fmt.Sprintf("{\"remaining\":%d}\n", want) {
		t.Fatalf("recovery code status for own credential = HTTP %d, expected count %d", rec.Code, want)
	}
}

func TestRecoveryCodeGenerationRequiresOwnRecentAuth(t *testing.T) {
	f := newRecoveryFixture(t)
	_, token := f.signIn(t, f.alice.Name, alicePassword)
	_, otherSession := f.signIn(t, f.alice.Name, alicePassword)
	assertRecoveryCount(t, f.loginFixture, token, 0)
	for _, tc := range []struct {
		method, token, code string
		status              int
	}{
		{http.MethodPost, token, schema.ErrorCodeReauthRequired, http.StatusForbidden},
		{http.MethodGet, f.aliceTok, schema.ErrorCodeOwnSignInRequired, http.StatusForbidden},
		{http.MethodPost, f.aliceTok, schema.ErrorCodeOwnSignInRequired, http.StatusForbidden},
		{http.MethodGet, "", "unauthenticated", http.StatusUnauthorized},
		{http.MethodPost, "", "unauthenticated", http.StatusUnauthorized},
	} {
		assertErrorBody(t, f.send(t, tc.method, recoveryCodesPath, tc.token, "", ""), tc.status, tc.code)
	}
	if rec := f.reauth(t, token, alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth HTTP %d", rec.Code)
	}
	assertErrorBody(t, f.send(t, http.MethodPost, recoveryCodesPath, otherSession, "", ""), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	codes := generateRecoveryCodes(t, f.loginFixture, token)
	stored := strings.Split(f.queryString(t, "SELECT group_concat(code_hash, ',') FROM password_recovery_codes"), ",")
	seen := make(map[string]bool)
	for _, code := range codes {
		digest := sha256Hex(code)
		if !schema.ValidRecoveryCode(code) || seen[code] || !slices.Contains(stored, digest) || slices.Contains(stored, code) {
			t.Fatal("generated codes must be unique, canonical and stored as digests")
		}
		seen[code] = true
	}
	assertRecoveryCount(t, f.loginFixture, token, 10)
	fresh := generateRecoveryCodes(t, f.loginFixture, token)
	for _, code := range fresh {
		if seen[code] {
			t.Fatal("the generated set overlaps the previous set")
		}
	}
	req := schema.RedeemRecoveryCodeRequestV1{Name: f.alice.Name, Code: codes[0], Password: newAlicePassword}
	assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	assertRecoveryCount(t, f.loginFixture, token, 10)
	f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
	assertErrorBody(t, f.send(t, http.MethodPost, recoveryCodesPath, token, "", ""), http.StatusForbidden, schema.ErrorCodeReauthRequired)
}

func TestRecoveryCodeResetSurvivesChangeAndSignOutEverywhere(t *testing.T) {
	logs := captureLogs(t)
	f := newRecoveryFixture(t)
	_, token := f.signIn(t, f.alice.Name, alicePassword)
	if rec := f.reauth(t, token, alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth HTTP %d", rec.Code)
	}
	codes := generateRecoveryCodes(t, f.loginFixture, token)
	rec := f.change(t, token, alicePassword, newAlicePassword)
	if rec.Code != http.StatusOK {
		t.Fatalf("change password HTTP %d", rec.Code)
	}
	token = decodeBody[schema.PasswordUpdatedResponseV1](t, rec).Token
	assertRecoveryCount(t, f.loginFixture, token, 10)
	rec = f.send(t, http.MethodPost, fmt.Sprintf("/v1/principals/%d/credentials/revoke-all", f.alice.ID), token, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sign out everywhere HTTP %d", rec.Code)
	}
	credentialID, token := f.signIn(t, f.alice.Name, newAlicePassword)
	assertRecoveryCount(t, f.loginFixture, token, 10)
	if rec := f.reauth(t, token, newAlicePassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth HTTP %d", rec.Code)
	}
	link := f.link(t, schema.SignInLinkPurposeReset, f.alice.ID)
	const resetPassword = "another private all-new passphrase"
	req := schema.RedeemRecoveryCodeRequestV1{Name: strings.ToUpper(f.alice.Name), Code: codes[0], Password: resetPassword}
	rec = redeemRecoveryCode(t, f.loginFixture, req, "")
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"revoked\":1,\"passkeys_removed\":{\"removed\":[]}}\n" {
		t.Fatalf("code reset HTTP %d, expected revocation count alone", rec.Code)
	}
	assertSignedOut(t, f.do(t, http.MethodGet, "/v1/whoami", token, ""))
	if ok, err := f.srv.store.RecentAuthStands(context.Background(), credentialID, f.srv.now()); err != nil || ok {
		t.Errorf("previous proof after reset = %t, %v", ok, err)
	}
	assertErrorBody(t, f.reset(t, link.Code, resetPassword), http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid)
	for _, code := range codes[:2] {
		req.Code = code
		assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	}
	assertErrorBody(t, f.login(t, f.alice.Name, newAlicePassword, ""), http.StatusUnauthorized, schema.ErrorCodeAuthFailed)
	_, signedIn := f.signIn(t, f.alice.Name, resetPassword)
	assertRecoveryCount(t, f.loginFixture, signedIn, 0)
	notices := f.notices(t, signedIn)
	if len(notices) != 1 || notices[0].Kind != schema.AccountNoticeKindPasswordResetWithRecoveryCode ||
		notices[0].ByName != schema.AccountNoticeMakerSelfService {
		t.Fatal("expected an account notice with the recovery method and system maker")
	}
	actAsPath := fmt.Sprintf("/v1/principals/%d/credentials", f.alice.ID)
	rec = f.send(t, http.MethodPost, actAsPath, f.rootTok, inviteJSON(t, schema.CreateCredentialRequestV1{Label: "act-as"}), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("make act-as credential HTTP %d", rec.Code)
	}
	actAs := decodeBody[schema.CreateCredentialResponseV1](t, rec).Token
	if len(f.notices(t, actAs)) != 0 || len(f.notices(t, f.rootTok)) != 0 {
		t.Fatal("someone other than the account holder could read the notice")
	}
	audit := auditRows(t, f.authFixture, store.AuditPasswordReset)
	if len(audit) != 1 || audit[0].Actor != schema.AccountNoticeMakerSelfService || audit[0].Detail != "method=recovery_code replaced=true" {
		t.Fatal("reset audit must record the self-service actor and recovery method")
	}
	secretList := append(append([]string{}, codes...), resetPassword)
	persisted := f.queryString(t, "SELECT COALESCE(group_concat(detail, ' '), '') FROM audit_events") +
		f.queryString(t, "SELECT COALESCE(group_concat(by_name, ' '), '') FROM account_notices") + logs.buf.String()
	for _, secret := range secretList {
		if strings.Contains(persisted, secret) || strings.Contains(persisted, sha256Hex(secret)) {
			t.Fatal("a secret or digest reached an audit event or notice")
		}
	}
}

func TestRecoveryCodeRedemptionSerializes(t *testing.T) {
	f := newRecoveryFixture(t)
	_, token := f.signIn(t, f.alice.Name, alicePassword)
	if rec := f.reauth(t, token, alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth HTTP %d", rec.Code)
	}
	codes := generateRecoveryCodes(t, f.loginFixture, token)
	arrived := make(chan struct{}, 3)
	release := make(chan struct{})
	f.srv.beforePasswordWrite = func() { arrived <- struct{}{}; <-release }
	var requests sync.WaitGroup
	statuses := make(chan int, cap(arrived))
	for _, code := range []string{codes[0], codes[0], codes[1]} {
		requests.Go(func() {
			req := schema.RedeemRecoveryCodeRequestV1{Name: f.alice.Name, Code: code, Password: newAlicePassword}
			statuses <- redeemRecoveryCode(t, f.loginFixture, req, "").Code
		})
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for range cap(arrived) {
		select {
		case <-arrived:
		case <-timeout.C:
			close(release)
			requests.Wait()
			t.Fatal("the concurrent redemptions did not all reach the transaction boundary")
		}
	}
	close(release)
	requests.Wait()
	close(statuses)
	var won, refused int
	for status := range statuses {
		switch status {
		case http.StatusOK:
			won++
		case http.StatusNotFound:
			refused++
		}
	}
	if won != 1 || refused != 2 {
		t.Fatalf("concurrent redemptions = %d successes, %d refusals", won, refused)
	}
}

func TestRecoveryCodeOperatorTOTPAndKeptRevocation(t *testing.T) {
	f := &operatorFixture{newLoginFixture(t, Config{OperatorTOTP: store.OperatorTOTPOptional, TOTPKey: testTOTPKey(t)})}
	secret := f.enrolOperator(t, f.root.ID)
	kept := keptSignIn(t, f, secret)
	codeUsedForProof := f.code(secret)
	if rec := f.reauthOp(t, kept.Token, rootPassword, codeUsedForProof); rec.Code != http.StatusOK {
		t.Fatalf("reauth operator HTTP %d", rec.Code)
	}
	codes := generateRecoveryCodes(t, f.loginFixture, kept.Token)
	challenge := f.rootChallenge(t, rootPassword, otherAddress)
	req := schema.RedeemRecoveryCodeRequestV1{Name: f.root.Name, Code: codes[0], Password: newAlicePassword}
	for _, totp := range []string{"", "bad", codeUsedForProof, totpCodeAt(secret, totpStep(f.srv.now())+5)} {
		req.TOTP = totp
		assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	}
	assertRecoveryCount(t, f.loginFixture, kept.Token, 10)
	f.nextStep()
	req.TOTP, req.Password = f.code(secret), "aaaa"
	assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusBadRequest, schema.ErrorCodePasswordUnacceptable)
	req.Password = newAlicePassword
	if rec := redeemRecoveryCode(t, f.loginFixture, req, ""); rec.Code != http.StatusOK {
		t.Fatalf("operator code reset HTTP %d", rec.Code)
	}
	assertSignedOut(t, f.do(t, http.MethodGet, "/v1/whoami", kept.Token, ""))
	live, err := f.srv.store.CredentialLive(context.Background(), kept.Credential.ID)
	if err != nil || live {
		t.Fatalf("kept sign-in live = %t, %v", live, err)
	}
	assertErrorBody(t, f.completeLogin(t, challenge, req.TOTP, otherAddress), http.StatusUnauthorized, schema.ErrorCodeAuthFailed)
	challenge = f.rootChallenge(t, newAlicePassword, otherAddress)
	assertErrorBody(t, f.completeLogin(t, challenge, req.TOTP, otherAddress), http.StatusUnauthorized, schema.ErrorCodeAuthFailed)
	f.nextStep()
	if rec := f.completeLogin(t, challenge, f.code(secret), otherAddress); rec.Code != http.StatusOK {
		t.Fatalf("operator sign-in with a fresh step HTTP %d", rec.Code)
	}
}

func TestRecoveryCodeOperatorWithoutTOTP(t *testing.T) {
	f := newModeFixture(t, normalOptional).loginFixture
	rec := f.login(t, f.root.Name, rootPassword, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("password-only sign-in HTTP %d", rec.Code)
	}
	token := decodeBody[schema.LoginResponseV1](t, rec).Token
	if rec := (&recoveryFixture{loginFixture: f}).reauth(t, token, rootPassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth HTTP %d", rec.Code)
	}
	codes := generateRecoveryCodes(t, f, token)
	req := schema.RedeemRecoveryCodeRequestV1{Name: f.root.Name, Code: codes[0], Password: newAlicePassword, TOTP: "123456"}
	assertErrorBody(t, redeemRecoveryCode(t, f, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	assertRecoveryCount(t, f, token, 10)
}

func TestRecoveryCodeInvalidationAndEnumeration(t *testing.T) {
	for _, tc := range []struct {
		name       string
		invalidate func(*testing.T, *recoveryFixture)
	}{
		{"operator link reset", func(t *testing.T, f *recoveryFixture) {
			link := f.link(t, schema.SignInLinkPurposeReset, f.alice.ID)
			if rec := f.reset(t, link.Code, newAlicePassword); rec.Code != http.StatusOK {
				t.Fatalf("link reset HTTP %d", rec.Code)
			}
		}},
		{"disable and enable", func(t *testing.T, f *recoveryFixture) {
			for _, step := range []struct {
				action string
				want   int
			}{{"disable", http.StatusOK}, {"enable", http.StatusNoContent}} {
				path := fmt.Sprintf("/v1/principals/%d/%s", f.alice.ID, step.action)
				if rec := f.send(t, http.MethodPost, path, f.rootTok, "", ""); rec.Code != step.want {
					t.Fatalf("%s HTTP %d", step.action, rec.Code)
				}
				if step.action == "disable" {
					req := schema.RedeemRecoveryCodeRequestV1{Name: f.alice.Name, Code: unknownRecoveryCode, Password: newAlicePassword}
					assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			_, token := f.signIn(t, f.alice.Name, alicePassword)
			if rec := f.reauth(t, token, alicePassword); rec.Code != http.StatusOK {
				t.Fatalf("reauth HTTP %d", rec.Code)
			}
			codes := generateRecoveryCodes(t, f.loginFixture, token)
			baseline := redeemRecoveryCode(t, f.loginFixture, schema.RedeemRecoveryCodeRequestV1{
				Name: "unregistered", Code: unknownRecoveryCode, Password: newAlicePassword,
			}, "")
			assertErrorBody(t, baseline, http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
			for _, pair := range [][2]string{{f.alice.Name, unknownRecoveryCode}, {f.wren.Name, codes[0]}, {"unregistered", codes[0]}, {f.alice.Name, "malformed"}} {
				got := redeemRecoveryCode(t, f.loginFixture, schema.RedeemRecoveryCodeRequestV1{
					Name: pair[0], Code: pair[1], Password: newAlicePassword,
				}, "")
				if got.Code != baseline.Code || got.Body.String() != baseline.Body.String() {
					t.Fatal("recovery refusal varied by name or factor")
				}
			}
			tc.invalidate(t, f)
			if stored := f.queryString(t, "SELECT COUNT(*) FROM password_recovery_codes"); stored != "0" {
				t.Fatal("the account's former set remains after invalidation")
			}
			assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, schema.RedeemRecoveryCodeRequestV1{
				Name: f.alice.Name, Code: codes[0], Password: newAlicePassword,
			}, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
		})
	}
}

func TestRecoveryCodesInvalidatedByHostOperatorRecovery(t *testing.T) {
	f := newOperatorFixture(t)
	secret := f.enrolOperator(t, f.root.ID)
	_, token := f.operatorSession(t, secret)
	if rec := f.reauthOp(t, token, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
		t.Fatalf("reauth operator HTTP %d", rec.Code)
	}
	generateRecoveryCodes(t, f.loginFixture, token)
	if _, err := f.srv.store.RecoverOperator(context.Background(), f.root.ID, f.srv.now()); err != nil {
		t.Fatal(err)
	}
	if stored := f.queryString(t, "SELECT COUNT(*) FROM password_recovery_codes"); stored != "0" {
		t.Fatal("the host recovery kept the former recovery code set")
	}
}

func TestRecoveryCodesInvalidatedByHostSetupPasswordReplacement(t *testing.T) {
	f := newModeFixture(t, normalOptional)
	rec := f.login(t, f.root.Name, rootPassword, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("password-only sign-in HTTP %d", rec.Code)
	}
	token := decodeBody[schema.LoginResponseV1](t, rec).Token
	if rec := f.reauthOp(t, token, rootPassword, ""); rec.Code != http.StatusOK {
		t.Fatalf("reauth operator HTTP %d", rec.Code)
	}
	generateRecoveryCodes(t, f.loginFixture, token)
	setup := f.redeemSetup(t, f.hostSetupToken(t, f.root.ID))
	req := schema.SetPasswordRequestV1{Password: newAlicePassword}
	if rec := f.send(t, http.MethodPost, "/v1/password/mine", setup.Token, inviteJSON(t, req), ""); rec.Code != http.StatusOK {
		t.Fatalf("host setup password replacement HTTP %d", rec.Code)
	}
	if stored := f.queryString(t, "SELECT COUNT(*) FROM password_recovery_codes"); stored != "0" {
		t.Fatal("a host setup password replacement kept the former recovery code set")
	}
}

var invalidResetLink = schema.SignInLinkCodePrefix + strings.Repeat("A", schema.SignInLinkCodeLength-len(schema.SignInLinkCodePrefix))

func TestRecoveryCodeMalformedNameUsesOnlyAddressBudget(t *testing.T) {
	for _, tc := range []struct{ label, name string }{
		{"oversized", strings.Repeat("a", schema.MaxPrincipalNameLength+1)},
		{"control character", "al\nice"},
		{"empty", ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			f := newRecoveryFixture(t)
			limits := defaultInviteLimits()
			limits.redeemPerAddress.burst = 1
			f.srv.setInviteLimits(limits)
			req := schema.RedeemRecoveryCodeRequestV1{Name: tc.name, Code: unknownRecoveryCode, Password: newAlicePassword}
			assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
			if got := len(f.srv.logins.nameFailures.buckets); got != 0 {
				t.Errorf("name failure buckets = %d, want none", got)
			}
			assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusTooManyRequests, schema.ErrorCodeRateLimited)
		})
	}
}

func TestRecoveryCodeRefusalAuditsFoldedNameWithoutSecrets(t *testing.T) {
	f := newRecoveryFixture(t)
	req := schema.RedeemRecoveryCodeRequestV1{
		Name: strings.ToUpper(f.alice.Name), Code: unknownRecoveryCode, Password: newAlicePassword, TOTP: "123456",
	}
	assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	rows := auditRows(t, f.authFixture, auditPasswordResetRefused)
	if len(rows) != 1 {
		t.Fatalf("refusal audit rows = %d, want 1", len(rows))
	}
	row := rows[0]
	for _, secret := range []string{req.Code, req.TOTP, req.Password} {
		if strings.Contains(row.Actor+row.Subject+row.Detail, secret) {
			t.Fatal("a recovery factor or password reached the refusal audit")
		}
	}
	if want := `reason=recovery_code_invalid name_key="alice" count=1`; row.Detail != want {
		t.Errorf("refusal audit detail = %q, want %q", row.Detail, want)
	}
}

func TestRecoveryCodeRefusalsDoNotThinInviteAudit(t *testing.T) {
	f := newRecoveryFixture(t)
	req := schema.RedeemRecoveryCodeRequestV1{Code: unknownRecoveryCode, Password: newAlicePassword}
	// The fixture holds the clock fixed. Fill the named slots and use up
	// the overflow bucket's initial unthinned rows in the same window.
	for i := range maxDenialKinds + thinAfter {
		req.Name = fmt.Sprintf("unregistered-%d", i)
		assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	}
	assertErrorBody(t, f.redeemWithPassword(t, fakeInviteCode, "someone"), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
	rows := auditRows(t, f.authFixture, auditInviteRedeemRefused)
	if len(rows) != 1 {
		t.Fatalf("invite refusal audit rows = %d, want 1", len(rows))
	}
	if want := "reason=invite_invalid count=1"; rows[0].Detail != want {
		t.Errorf("invite refusal audit detail = %q, want %q", rows[0].Detail, want)
	}
}

func TestRecoveryCodeSharesResetLinkAddressBudget(t *testing.T) {
	f := newRecoveryFixture(t)
	f.srv.setInviteLimits(defaultInviteLimits())
	req := schema.RedeemRecoveryCodeRequestV1{Name: "unregistered", Code: unknownRecoveryCode, Password: newAlicePassword}
	const addr = "203.0.113.1:4321"
	reset := func() *httptest.ResponseRecorder {
		return f.send(t, http.MethodPost, "/v1/password/reset", "", inviteJSON(t, schema.ResetPasswordRequestV1{
			Code: invalidResetLink, Password: newAlicePassword,
		}), addr)
	}
	for i := range defaultRedeemPerAddress {
		if i%2 == 0 {
			assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, addr), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
		} else {
			assertErrorBody(t, reset(), http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid)
		}
	}
	for _, rec := range []*httptest.ResponseRecorder{redeemRecoveryCode(t, f.loginFixture, req, addr), reset()} {
		assertErrorBody(t, rec, http.StatusTooManyRequests, schema.ErrorCodeRateLimited)
		if rec.Header().Get("Retry-After") == "" {
			t.Error("missing Retry-After")
		}
	}
}

func TestFailedRedemptionFloodDoesNotBlockPasswordResets(t *testing.T) {
	f := newRecoveryFixture(t)
	f.srv.setInviteLimits(defaultInviteLimits())
	f.srv.setLoginLimits(defaultLoginLimits())
	_, token := f.signIn(t, f.alice.Name, alicePassword)
	if rec := f.reauth(t, token, alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth HTTP %d", rec.Code)
	}
	codes := generateRecoveryCodes(t, f.loginFixture, token)
	link := f.link(t, schema.SignInLinkPurposeReset, f.wren.ID)
	badLink := inviteJSON(t, schema.ResetPasswordRequestV1{Code: invalidResetLink, Password: newAlicePassword})
	before := f.srv.passwords.hashes.Load()
	for i := range defaultRedeemGlobal {
		addr := fmt.Sprintf("[2001:db8:0:%x::1]:4321", i)
		req := schema.RedeemRecoveryCodeRequestV1{
			Name: fmt.Sprintf("unknown-%d", i), Code: unknownRecoveryCode, Password: newAlicePassword,
		}
		assertErrorBody(t, f.send(t, http.MethodPost, "/v1/password/reset", "", badLink, addr),
			http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid)
		assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, addr),
			http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	}
	if got := f.srv.passwords.hashes.Load(); got != before {
		t.Errorf("failed redemptions hashed %d passwords", got-before)
	}
	if rec := f.reset(t, link.Code, newAlicePassword); rec.Code != http.StatusOK {
		t.Fatalf("valid link after flood returned HTTP %d", rec.Code)
	}
	req := schema.RedeemRecoveryCodeRequestV1{Name: f.alice.Name, Code: codes[0], Password: newAlicePassword}
	if rec := redeemRecoveryCode(t, f.loginFixture, req, ""); rec.Code != http.StatusOK {
		t.Fatalf("valid code after flood returned HTTP %d", rec.Code)
	}
}

func TestRecoveryCodeRefundsGlobalAfterStoreRefusal(t *testing.T) {
	f := newRecoveryFixture(t)
	limits := defaultInviteLimits()
	limits.redeemGlobal.burst = 1
	f.srv.setInviteLimits(limits)
	_, token := f.signIn(t, f.alice.Name, alicePassword)
	if rec := f.reauth(t, token, alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth HTTP %d", rec.Code)
	}
	codes := generateRecoveryCodes(t, f.loginFixture, token)
	link := f.link(t, schema.SignInLinkPurposeReset, f.wren.ID)

	var replacement []string
	f.srv.beforePasswordWrite = func() {
		replacement = generateRecoveryCodes(t, f.loginFixture, token)
	}
	req := schema.RedeemRecoveryCodeRequestV1{Name: f.alice.Name, Code: codes[0], Password: newAlicePassword}
	assertErrorBody(t, redeemRecoveryCode(t, f.loginFixture, req, ""), http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	f.srv.beforePasswordWrite = nil
	req.Code = replacement[0]
	if rec := redeemRecoveryCode(t, f.loginFixture, req, ""); rec.Code != http.StatusOK {
		t.Fatalf("valid replacement code returned HTTP %d after the earlier reset failed", rec.Code)
	}
	assertErrorBody(t, f.reset(t, link.Code, newAlicePassword), http.StatusTooManyRequests, schema.ErrorCodeRateLimited)
}

func TestRecoveryCodeUsesSignInNameFailureWindow(t *testing.T) {
	f := newOperatorFixture(t)
	f.srv.setLoginLimits(defaultLoginLimits())
	secret := f.enrolOperator(t, f.root.ID)
	_, token := f.operatorSession(t, secret)
	codes := generateRecoveryCodes(t, f.loginFixture, token)
	member := &recoveryFixture{loginFixture: f.loginFixture}
	_, memberToken := member.signIn(t, f.alice.Name, alicePassword)
	if rec := member.reauth(t, memberToken, alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth HTTP %d", rec.Code)
	}
	memberCodes := generateRecoveryCodes(t, f.loginFixture, memberToken)

	wrong := "000000"
	for i := 1; ; i++ {
		if _, matches := matchTOTP(secret, wrong, f.srv.now(), 0); !matches {
			break
		}
		wrong = fmt.Sprintf("%06d", i)
	}
	req := schema.RedeemRecoveryCodeRequestV1{Name: f.root.Name, Code: codes[0], Password: newAlicePassword}
	for i, guess := range []struct{ code, totp string }{
		{unknownRecoveryCode, f.code(secret)},
		{"malformed", f.code(secret)},
		{codes[0], ""},
		{codes[0], "malformed"},
		{codes[0], wrong},
	} {
		if i%2 == 0 {
			req.Name = strings.ToUpper(f.root.Name)
		} else {
			req.Name = f.root.Name
		}
		req.Code, req.TOTP = guess.code, guess.totp
		rec := redeemRecoveryCode(t, f.loginFixture, req, fmt.Sprintf("203.0.113.%d:4321", i+1))
		assertErrorBody(t, rec, http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	}
	req.Code, req.TOTP = codes[0], f.code(secret)
	known := redeemRecoveryCode(t, f.loginFixture, req, "")
	assertErrorBody(t, known, http.StatusTooManyRequests, schema.ErrorCodeRateLimited)
	if want := (defaultLoginFailureWindow / defaultLoginFailuresPerName).Seconds(); known.Header().Get("Retry-After") != fmt.Sprint(want) {
		t.Errorf("Retry-After = %q, want %v seconds", known.Header().Get("Retry-After"), want)
	}
	assertErrorBody(t, f.login(t, f.root.Name, rootPassword, ""), http.StatusTooManyRequests, schema.ErrorCodeRateLimited)

	req.Name = "unregistered"
	for i := range defaultLoginFailuresPerName {
		rec := redeemRecoveryCode(t, f.loginFixture, req, fmt.Sprintf("203.0.113.%d:4321", i+1))
		assertErrorBody(t, rec, http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid)
	}
	unknown := redeemRecoveryCode(t, f.loginFixture, req, "")
	if unknown.Code != known.Code || unknown.Body.String() != known.Body.String() ||
		unknown.Header().Get("Retry-After") != known.Header().Get("Retry-After") {
		t.Fatal("throttled recovery refusal varied by name")
	}
	req.Name, req.Code, req.TOTP = f.alice.Name, memberCodes[0], ""
	if rec := redeemRecoveryCode(t, f.loginFixture, req, ""); rec.Code != http.StatusOK {
		t.Fatalf("valid code for another name returned HTTP %d", rec.Code)
	}
	f.advance(defaultLoginFailureWindow)
	req.Name, req.Code, req.TOTP = f.root.Name, codes[0], f.code(secret)
	if rec := redeemRecoveryCode(t, f.loginFixture, req, ""); rec.Code != http.StatusOK {
		t.Fatalf("valid operator code after refill returned HTTP %d", rec.Code)
	}
}
