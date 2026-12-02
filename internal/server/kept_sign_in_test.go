package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

const keptTestDevice = "Workstation"

func startDesktopLogin(t *testing.T, f *operatorFixture, name, password, client string, keep bool, device string) schema.LoginResponseV1 {
	t.Helper()
	rec := f.send(t, "POST", "/v1/login", "", inviteJSON(t, schema.LoginRequestV1{
		Name: name, Password: password, Client: client, Keep: keep, DeviceName: device,
	}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200", rec.Code)
	}
	return decodeBody[schema.LoginResponseV1](t, rec)
}

func keptSignIn(t *testing.T, f *operatorFixture, secret []byte) schema.LoginResponseV1 {
	t.Helper()
	ch := startDesktopLogin(t, f, f.root.Name, rootPassword, schema.SignInClientDesktop, true, keptTestDevice)
	if ch.Next != schema.LoginNextTOTP || ch.Credential != nil || ch.Token != "" {
		t.Fatal("password step did not answer with only a challenge")
	}
	rec := f.completeLogin(t, ch.Challenge, f.code(secret), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("TOTP status = %d, want 200", rec.Code)
	}
	done := decodeBody[schema.LoginResponseV1](t, rec)
	if done.Credential == nil || done.Credential.Kept == nil || !*done.Credential.Kept {
		t.Fatal("TOTP completion did not issue a kept sign-in")
	}
	f.nextStep()
	return done
}

func TestKeptOperatorSignInOptIn(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		firstClient, lastClient string
		firstKeep, lastKeep     bool
		enrolled, member        bool
		totpOptional, off       bool
		storedOff, wrongCode    bool
		wantKept                bool
		wantStatus              int
	}{
		{name: "desktop opts in with password", firstClient: "desktop", firstKeep: true, enrolled: true, wantKept: true},
		{name: "desktop opts in at TOTP", lastClient: "desktop", lastKeep: true, enrolled: true, wantKept: true},
		{name: "optional TOTP policy still permits enrolled operator", firstClient: "desktop", firstKeep: true, enrolled: true, totpOptional: true, wantKept: true},
		{name: "desktop with no opt-in", firstClient: "desktop", enrolled: true},
		{name: "web opt-in", firstClient: "web", firstKeep: true, lastClient: "web", lastKeep: true, enrolled: true},
		{name: "opt-in with no client declaration", firstKeep: true, lastKeep: true, enrolled: true},
		{name: "client declaration and opt-in in different requests", firstClient: "desktop", lastKeep: true, enrolled: true},
		{name: "password-only operator with optional TOTP", firstClient: "desktop", firstKeep: true, totpOptional: true},
		{name: "operator without TOTP under required policy", firstClient: "desktop", firstKeep: true, wantStatus: http.StatusUnauthorized},
		{name: "member unaffected", firstClient: "desktop", firstKeep: true, member: true},
		{name: "configured off", firstClient: "desktop", firstKeep: true, lastClient: "desktop", lastKeep: true, enrolled: true, off: true},
		{name: "stored policy off", firstClient: "desktop", firstKeep: true, lastClient: "desktop", lastKeep: true, enrolled: true, storedOff: true},
		{name: "wrong TOTP", firstClient: "desktop", firstKeep: true, enrolled: true, wrongCode: true, wantStatus: http.StatusUnauthorized},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{TOTPKey: testTOTPKey(t), DisableOperatorKeepSignIn: tt.off}
			if tt.totpOptional {
				cfg.OperatorTOTP = store.OperatorTOTPOptional
			}
			f := &operatorFixture{newLoginFixture(t, cfg)}
			st := f.srv.store
			ctx := context.Background()
			if _, err := st.StartModeWithKeepSignIn(ctx, store.ModeNormal, tt.totpOptional, !tt.storedOff, f.srv.now()); err != nil {
				t.Fatal(err)
			}
			var secret []byte
			if tt.enrolled {
				secret = f.enrolOperator(t, f.root.ID)
			}
			name, pass, id := f.root.Name, rootPassword, f.root.ID
			if tt.member {
				name, pass, id = f.alice.Name, alicePassword, f.alice.ID
			}
			rec := f.send(t, "POST", "/v1/login", "", inviteJSON(t, schema.LoginRequestV1{
				Name: name, Password: pass, Client: tt.firstClient, Keep: tt.firstKeep, DeviceName: keptTestDevice,
			}), "")
			if tt.enrolled {
				if rec.Code != http.StatusOK {
					t.Fatalf("password step = %d, want 200", rec.Code)
				}
				first := decodeBody[schema.LoginResponseV1](t, rec)
				if first.Next != schema.LoginNextTOTP || first.Credential != nil || first.Token != "" {
					t.Fatal("password step did not answer with only a challenge")
				}
				code := f.code(secret)
				if tt.wrongCode {
					code = totpCodeAt(secret, totpStep(f.srv.now())+3)
				}
				rec = f.send(t, "POST", "/v1/login/totp", "", inviteJSON(t, schema.TOTPLoginRequestV1{
					Challenge: first.Challenge, Code: code, Client: tt.lastClient, Keep: tt.lastKeep, DeviceName: keptTestDevice,
				}), "")
			}
			if tt.wantStatus == http.StatusUnauthorized {
				assertErrorBody(t, rec, http.StatusUnauthorized, schema.ErrorCodeAuthFailed)
			} else {
				if rec.Code != http.StatusOK {
					t.Fatalf("sign-in status = %d, want 200", rec.Code)
				}
				done := decodeBody[schema.LoginResponseV1](t, rec)
				if done.Next != schema.LoginNextSignedIn || done.Credential == nil || done.Token == "" {
					t.Fatal("sign-in did not return a credential")
				}
				c := done.Credential
				if tt.member {
					if c.Kept != nil || c.DeviceName != "" || !c.Renews || c.IdleExpiresAt != nil {
						t.Errorf("member session changed: %+v", c)
					}
				} else if c.Kept == nil || *c.Kept != tt.wantKept {
					t.Errorf("operator kept = %v, want explicit %t", c.Kept, tt.wantKept)
				} else if !tt.wantKept && (c.DeviceName != "" || c.ExpiresAt == nil || c.IdleExpiresAt == nil ||
					c.ExpiresAt.Time().Sub(c.CreatedAt.Time()) != 12*time.Hour || c.IdleExpiresAt.Time().Sub(c.CreatedAt.Time()) != time.Hour) {
					t.Errorf("window session bounds or device name changed: %+v", c)
				}
			}
			notices, err := st.ListAccountNotices(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantKept != slices.ContainsFunc(notices, func(n schema.AccountNoticeV1) bool {
				return n.Kind == schema.AccountNoticeKindOperatorSignInKept && n.DeviceName == keptTestDevice
			}) {
				t.Error("kept sign-in notice disagrees with issuance")
			}
		})
	}
}

func TestKeptOperatorSignInProofAndVisibility(t *testing.T) {
	f := newOperatorFixture(t)
	secret := f.enrolOperator(t, f.root.ID)
	done := keptSignIn(t, f, secret)
	tok := done.Token

	auth := f.whoamiAuth(t, tok)
	if !auth.Kept || auth.RecentAuthUntil != nil {
		t.Errorf("kept auth state = %+v, want kept and no proof", auth)
	}
	rec := f.send(t, "GET", "/v1/credentials/mine", tok, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list sign-ins status = %d", rec.Code)
	}
	mine := decodeBody[schema.ListOwnCredentialsResponseV1](t, rec)
	if !slices.ContainsFunc(mine.Credentials, func(c schema.OwnCredentialV1) bool {
		return c.ID == done.Credential.ID && c.Kept && c.Current && c.DeviceName == keptTestDevice && c.Label == "Kept on "+keptTestDevice
	}) {
		t.Error("kept sign-in missing from own list")
	}
	_, issuedToken := mustCredential(t, f.authFixture, f.root.ID, nil)
	for _, tt := range []struct {
		name, token string
		want        int
	}{
		{"kept sign-in is self-made", tok, 1},
		{"act-as credential on same account", issuedToken, 0},
		{"another member", f.aliceTok, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.send(t, "GET", "/v1/notices/mine", tt.token, "", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("notice status = %d", rec.Code)
			}
			notices := decodeBody[schema.ListAccountNoticesResponseV1](t, rec).Notices
			if len(notices) != tt.want {
				t.Errorf("notices = %d, want %d", len(notices), tt.want)
			}
		})
	}
	assertErrorBody(t, f.sensitive(t, tok), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	wrongCode := totpCodeAt(secret, totpStep(f.srv.now())+3)
	for _, tt := range []struct {
		name, password, code string
		want                 int
		codeError            string
	}{
		{"bearer alone", "", "", http.StatusBadRequest, "invalid_request"},
		{"password alone", rootPassword, "", http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
		{"wrong password", "wrong", f.code(secret), http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
		{"wrong TOTP", rootPassword, wrongCode, http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertErrorBody(t, f.reauthOp(t, tok, tt.password, tt.code), tt.want, tt.codeError)
		})
	}
	rec = f.reauthOp(t, tok, rootPassword, f.code(secret))
	if rec.Code != http.StatusOK {
		t.Fatalf("password and TOTP reauth = %d", rec.Code)
	}
	until := decodeBody[schema.ReauthResponseV1](t, rec).Until
	if want := f.srv.now().Truncate(time.Millisecond).Add(10 * time.Minute); !until.Time().Equal(want) {
		t.Errorf("proof until %v, want %v", until, want)
	}
	if rec := f.sensitive(t, tok); rec.Code != http.StatusCreated {
		t.Errorf("sensitive action with proof = %d", rec.Code)
	}
	f.advance(10 * time.Minute)
	assertErrorBody(t, f.sensitive(t, tok), http.StatusForbidden, schema.ErrorCodeReauthRequired)
}

func TestKeptOperatorSignInRevocation(t *testing.T) {
	for _, tt := range []struct {
		name, method, route, reason string
	}{
		{"own sign-out", "DELETE", "/v1/credentials/current", "reason=self"},
		{"Your sign-ins", "DELETE", "/v1/credentials/mine/%d", "reason=self"},
		{"Sign out everywhere", "POST", "/v1/principals/%d/credentials/revoke-all", "reason=revoke-all"},
		{"operator revoke-all", "POST", "/v1/principals/%d/credentials/revoke-all", "reason=revoke-all"},
		{"password change", "PUT", "/v1/password/mine", "reason=password changed"},
		{"host operator recovery", "", "", "reason=operator recovery"},
		{"password replacement", "", "", "reason=password replaced"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newOperatorFixture(t)
			secret := f.enrolOperator(t, f.root.ID)
			done := keptSignIn(t, f, secret)
			tok, route, body := done.Token, tt.route, ""
			switch tt.name {
			case "Your sign-ins":
				route = fmt.Sprintf(route, done.Credential.ID)
			case "Sign out everywhere", "operator revoke-all":
				route = fmt.Sprintf(route, f.root.ID)
				if tt.name == "operator revoke-all" {
					f.exec(t, "UPDATE principals SET role = 'operator', owner = 1 WHERE id = ?", f.alice.ID)
					tok = f.aliceTok
				}
			case "password change":
				body = inviteJSON(t, schema.ChangePasswordRequestV1{
					Current: rootPassword, Password: "a separate passphrase for this test", Code: f.code(secret),
				})
			case "password replacement":
				f.setPassword(t, f.root.ID, "another passphrase for this test")
			case "host operator recovery":
				if _, err := f.srv.store.RecoverOperator(context.Background(), f.root.ID, f.srv.now()); err != nil {
					t.Fatal(err)
				}
			}
			if route != "" {
				rec := f.send(t, tt.method, route, tok, body, "")
				if rec.Code >= 300 {
					t.Fatalf("revoke status = %d, body %s", rec.Code, rec.Body)
				}
				if tt.name == "password change" {
					update := decodeBody[schema.PasswordUpdatedResponseV1](t, rec)
					c := update.Credential
					if c == nil || c.Kept != nil || c.ExpiresAt == nil || c.ExpiresAt.Time().Sub(c.CreatedAt.Time()) != 12*time.Hour {
						t.Error("password change did not replace the kept sign-in with a window session")
					}
				}
			}
			if got := f.status(t, done.Token); got != http.StatusUnauthorized {
				t.Errorf("kept session after revocation = %d", got)
			}
			prefix := fmt.Sprintf("credential=%d ", done.Credential.ID)
			for _, want := range []struct{ action, detail string }{
				{"credential_created", "kept operator sign-in"},
				{"credential_revoked", tt.reason},
			} {
				rows := auditRows(t, f.authFixture, want.action)
				if !slices.ContainsFunc(rows, func(e store.AuditEvent) bool {
					return strings.HasPrefix(e.Detail, prefix) && strings.Contains(e.Detail, want.detail)
				}) {
					t.Errorf("missing %s audit for kept sign-in", want.action)
				}
				for _, e := range rows {
					if strings.Contains(e.Detail, done.Token) || strings.Contains(e.Detail, rootPassword) || strings.Contains(e.Detail, keptTestDevice) {
						t.Error("audit row contains credential material or the device name")
					}
				}
			}
		})
	}
}
