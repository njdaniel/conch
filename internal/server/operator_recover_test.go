package server

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// conchd operator recover against a server that is running (issue #3175):
// the old password signs nobody in, on any server mode, until the setup
// token it printed is used.

// recoverModes are the three kinds of server.
var recoverModes = []struct {
	name     string
	settings serverSettings
}{
	{"required", normalRequired},
	{"optional", normalOptional},
	{"temporary", temporary},
}

const recoveredPassword = "a recovered and private passphrase"

// hostRecover recovers root as the command does: through a handle of its own
// on the database the server has open.
func (f *operatorFixture) hostRecover(t *testing.T) store.Recovery {
	t.Helper()
	path, ok := testDBPaths.Load(f.srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	host, err := store.Open(context.Background(), path.(string))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()
	rec, err := host.RecoverOperator(context.Background(), f.root.ID, f.srv.now())
	if err != nil {
		t.Fatalf("RecoverOperator = %v", err)
	}
	return rec
}

// sameAnswer fails unless got is want to the byte, headers included, but for
// the request id, which every answer has its own of.
func sameAnswer(t *testing.T, what string, got, want *httptest.ResponseRecorder) {
	t.Helper()
	headers := func(r *httptest.ResponseRecorder) http.Header {
		h := r.Header().Clone()
		h.Del("X-Request-Id")
		return h
	}
	if got.Code != want.Code || got.Body.String() != want.Body.String() || !maps.EqualFunc(headers(got), headers(want), slices.Equal[[]string]) {
		t.Errorf("%s = %d %s %v, want the answer to a wrong password, %d %s %v",
			what, got.Code, got.Body, got.Header(), want.Code, want.Body, want.Header())
	}
}

// signInFully signs root in with password and, when secret is not nil, a
// code, and returns the session's token.
func (f *operatorFixture) signInFully(t *testing.T, password string, secret []byte) string {
	t.Helper()
	if secret != nil {
		rec := f.completeLogin(t, f.rootChallenge(t, password, ""), f.code(secret), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("login/totp = %d %s", rec.Code, rec.Body)
		}
		f.nextStep()
		return decodeBody[schema.LoginResponseV1](t, rec).Token
	}
	rec := f.login(t, "root", password, "")
	resp := decodeBody[schema.LoginResponseV1](t, rec)
	if rec.Code != http.StatusOK || resp.Next != schema.LoginNextSignedIn {
		t.Fatalf("login = %d %s", rec.Code, rec.Body)
	}
	return resp.Token
}

func TestOperatorRecoverEndsThePassword(t *testing.T) {
	for _, mode := range recoverModes {
		for _, enrolled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, enrolled %t", mode.name, enrolled), func(t *testing.T) {
				f := newModeFixture(t, mode.settings)
				session, _ := rootSession(t, f, mode.settings, enrolled)
				f.advance(defaultLoginFailureWindow)
				wrong := f.login(t, "root", "not root's password at all", "")
				assertErrorBody(t, wrong, http.StatusUnauthorized, schema.ErrorCodeAuthFailed)

				rec := f.hostRecover(t)
				sameAnswer(t, "the old password after the recovery", f.login(t, "root", rootPassword, ""), wrong)
				for name, tok := range map[string]string{"session": session, "script credential": f.rootTok} {
					if got := f.status(t, tok); got != http.StatusUnauthorized {
						t.Errorf("the %s = %d after the recovery, want 401", name, got)
					}
				}

				// A second run replaces the token and opens nothing.
				again := f.hostRecover(t)
				assertErrorBody(t, f.send(t, "POST", "/v1/setup/redeem", "",
					inviteJSON(t, schema.RedeemSetupTokenRequestV1{Token: rec.Setup.Token}), ""), http.StatusNotFound, schema.ErrorCodeSetupTokenInvalid)
				sameAnswer(t, "the old password after recovering again", f.login(t, "root", rootPassword, ""), wrong)

				setup := f.redeemSetup(t, again.Setup.Token)
				if setup.Auth.PasswordSet || setup.Auth.SetupComplete {
					t.Errorf("the recovered operator's setup starts at %+v, want no password", setup.Auth)
				}
				sameAnswer(t, "the old password with the token redeemed", f.login(t, "root", rootPassword, ""), wrong)
				if r := f.send(t, "POST", "/v1/password/mine", setup.Token,
					inviteJSON(t, schema.SetPasswordRequestV1{Password: recoveredPassword}), ""); r.Code != http.StatusOK {
					t.Fatalf("set password = %d %s", r.Code, r.Body)
				}
				var secret []byte
				if !mode.settings.allowed(t) {
					secret = f.enroll(t, setup.Token)
					if r := f.confirm(t, setup.Token, f.code(secret)); r.Code != http.StatusNoContent {
						t.Fatalf("confirm = %d %s", r.Code, r.Body)
					}
					f.nextStep()
				}
				f.advance(defaultLoginFailureWindow)
				sameAnswer(t, "the old password after setup", f.login(t, "root", rootPassword, ""), wrong)
				tok := f.signInFully(t, recoveredPassword, secret)
				if got := f.status(t, tok); got != http.StatusOK {
					t.Errorf("the new session = %d, want 200", got)
				}
			})
		}
	}
}

// A recovery that lands while a sign-in is between verifying the old password
// and issuing what it earned wins, whether that was a session or a challenge.
func TestOperatorRecoverBeatsASignInUnderWay(t *testing.T) {
	for _, mode := range recoverModes {
		for _, enrolled := range []bool{false, true} {
			if !enrolled && !mode.settings.allowed(t) {
				continue // such a sign-in is refused before there is anything to race
			}
			t.Run(fmt.Sprintf("%s, enrolled %t", mode.name, enrolled), func(t *testing.T) {
				f := newModeFixture(t, mode.settings)
				if enrolled {
					f.enrolOperator(t, f.root.ID)
				}
				wrong := f.login(t, "root", "not root's password at all", "")
				before := f.credentialCount(t, f.root.ID)
				raced := false
				f.srv.beforeLoginIssue = func() {
					raced = true
					f.hostRecover(t)
				}
				sameAnswer(t, "the sign-in under way", f.login(t, "root", rootPassword, ""), wrong)
				f.srv.beforeLoginIssue = nil
				if !raced {
					t.Error("the sign-in never reached the point it was to race at")
				}
				if after := f.credentialCount(t, f.root.ID); after != before {
					t.Errorf("the losing sign-in made %d credentials", after-before)
				}
				if n := f.queryString(t, "SELECT COUNT(*) FROM pending_logins WHERE spent_at IS NULL"); n != "0" {
					t.Errorf("%s challenges are open after the recovery", n)
				}
			})
		}
	}
}
