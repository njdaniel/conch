package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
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
	return keptSignInAs(t, f, f.root.Name, rootPassword, secret)
}

func keptSignInAs(t *testing.T, f *operatorFixture, name, password string, secret []byte) schema.LoginResponseV1 {
	t.Helper()
	ch := startDesktopLogin(t, f, name, password, schema.SignInClientDesktop, true, keptTestDevice)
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

func TestKeptOperatorDecisionFullChain(t *testing.T) {
	ctx := context.Background()
	ntfy := newNtfyRecorder(t)
	f := &operatorFixture{newLoginFixture(t, Config{
		TOTPKey: testTOTPKey(t),
		Ntfy: approvals.NtfyConfig{
			Server: ntfy.srv.URL, ApprovalsTopic: "approvals", UrgentTopic: "urgent", Timeout: time.Second,
		},
	})}
	d := &doorFixture{authFixture: f.authFixture, approvalCh: f.blue, agent: f.bot, agentTok: f.botTok}
	yes := true
	if _, err := f.srv.store.PutChannelMember(ctx, "system", d.approvalCh.ID, f.root.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	d.grant(t, d.agent.ID, schema.PermManageMembers)
	secret := f.enrolOperator(t, f.root.ID)
	kept := keptSignIn(t, f, secret)

	id := d.submitGated(t, submitBody(schema.AdminActionDisableMember, principalTarget(f.alice.ID), "", "alice asked to leave"))
	ntfy.waitFor(t, 1)
	path := fmt.Sprintf("/v1/approvals/%d/decisions", id)
	body := inviteJSON(t, schema.CastDecisionRequestV1{OptionID: "run", Reason: "approved"})
	decide := func() *httptest.ResponseRecorder {
		return f.send(t, "POST", path, kept.Token, body, "")
	}
	reauth := func() {
		t.Helper()
		if rec := f.reauthOp(t, kept.Token, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
			t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
		}
	}
	assertErrorBody(t, decide(), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	reauth()
	// The proof can expire after request authentication and before the write.
	f.srv.beforeDecide = func() { f.advance(schema.RecentAuthLifetimeSeconds * time.Second) }
	assertErrorBody(t, decide(), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	f.srv.beforeDecide = nil

	a, err := f.srv.store.ApprovalByID(ctx, id)
	if err != nil || a.State != schema.ApprovalStatePending || ntfy.count() != 1 || d.aliceDisabled(t) {
		t.Fatalf("after refused decisions: state=%s err=%v notifications=%d disabled=%t", a.State, err, ntfy.count(), d.aliceDisabled(t))
	}
	reauth()
	rec := decide()
	if rec.Code != http.StatusOK || decodeBody[schema.CastDecisionResponseV1](t, rec).State != schema.ApprovalStateResolved {
		t.Fatalf("decision with a fresh proof = %d %s", rec.Code, rec.Body)
	}
	ntfy.waitFor(t, 2)
	rec = d.run(t, id, d.agentTok)
	if rec.Code != http.StatusOK {
		t.Fatalf("run = %d %s", rec.Code, rec.Body)
	}
	res := decodeBody[schema.AdminActionResultV1](t, rec)
	if res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusOK || !d.aliceDisabled(t) {
		t.Fatalf("run result = %+v, alice disabled=%t", res, d.aliceDisabled(t))
	}

	agent := fmt.Sprintf("principal:%d", d.agent.ID)
	operator := fmt.Sprintf("principal:%d", f.root.ID)
	subject := fmt.Sprintf("approval:%d", id)
	target := fmt.Sprintf("principal:%d", f.alice.ID)
	var chain []string
	for _, e := range f.audit(t) {
		if e.Subject == subject || (e.Subject == target && e.Action == "principal_disabled") {
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	want := []string{
		store.AuditApprovalCreated + " " + agent,
		store.AuditAdminActionRequested + " " + agent,
		approvals.AuditNotifySent + " system",
		store.AuditDecisionCast + " " + operator,
		store.AuditApprovalResolved + " system",
		approvals.AuditNotifySent + " system",
		"principal_disabled " + agent,
		store.AuditAdminActionRan + " " + agent,
	}
	if !slices.Equal(chain, want) {
		t.Errorf("audit chain = %q, want %q", chain, want)
	}
}

func TestKeptSignInNoticeDismissal(t *testing.T) {
	for _, method := range []string{"window sign-in", "re-authenticated kept sign-in"} {
		t.Run(method, func(t *testing.T) {
			f := newOperatorFixture(t)
			secret := f.enrolOperator(t, f.root.ID)
			kept := keptSignIn(t, f, secret)
			list := func(token string) []schema.AccountNoticeV1 {
				t.Helper()
				rec := f.send(t, "GET", "/v1/notices/mine", token, "", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("list notices = %d %s", rec.Code, rec.Body)
				}
				return decodeBody[schema.ListAccountNoticesResponseV1](t, rec).Notices
			}
			notices := list(kept.Token)
			if len(notices) != 1 || notices[0].Kind != schema.AccountNoticeKindOperatorSignInKept {
				t.Fatalf("kept sign-in notices = %+v, want one", notices)
			}
			id := notices[0].ID
			path := fmt.Sprintf("/v1/notices/mine/%d", id)
			assertErrorBody(t, f.send(t, "DELETE", path, kept.Token, "", ""), http.StatusForbidden, schema.ErrorCodeReauthRequired)
			assertErrorBody(t, f.send(t, "DELETE", path, f.aliceTok, "", ""), http.StatusNotFound, schema.ErrorCodeNoticeNotFound)
			_, window := f.operatorSession(t, secret)
			if got := list(window); len(got) != 1 || got[0].ID != id {
				t.Fatalf("notice after refused dismissal and a new sign-in = %+v", got)
			}
			if got := auditRows(t, f.authFixture, store.AuditAccountNoticeDismissed); len(got) != 0 {
				t.Fatalf("refused dismissals left success audit rows: %+v", got)
			}
			f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
			dismisser := window
			if method == "re-authenticated kept sign-in" {
				dismisser = kept.Token
				if rec := f.reauthOp(t, dismisser, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
					t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
				}
			}
			for range 2 {
				if rec := f.send(t, "DELETE", path, dismisser, "", ""); rec.Code != http.StatusNoContent {
					t.Fatalf("dismiss = %d %s", rec.Code, rec.Body)
				}
			}
			if got := list(window); len(got) != 0 {
				t.Errorf("notices after dismissal = %+v, want none", got)
			}
			rows := auditRows(t, f.authFixture, store.AuditAccountNoticeDismissed)
			if len(rows) != 1 || rows[0].Actor != fmt.Sprintf("principal:%d", f.root.ID) ||
				rows[0].Subject != fmt.Sprintf("account_notice:%d", id) || rows[0].Detail != "kind="+string(notices[0].Kind) {
				t.Errorf("dismissal audit = %+v, want one row naming the operator and notice", rows)
			}
		})
	}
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
		{"password replacement", "POST", "/v1/password/mine", "reason=password replaced"},
		{"operator demotion", "PUT", "/v1/principals/%d/role", "reason=operator demoted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newOperatorFixture(t)
			name, password, principalID := f.root.Name, rootPassword, f.root.ID
			if tt.name == "operator demotion" {
				name, password, principalID = f.alice.Name, alicePassword, f.alice.ID
				path := fmt.Sprintf("/v1/principals/%d/role", principalID)
				rec := f.send(t, "PUT", path, f.rootTok, inviteJSON(t, schema.RoleChangeRequestV1{Role: schema.RoleOperator}), "")
				if rec.Code != http.StatusOK {
					t.Fatalf("promote = %d %s", rec.Code, rec.Body)
				}
			}
			var setupToken string
			if tt.name == "password replacement" {
				// Issue a separate host setup credential while setup is still incomplete.
				setupToken = f.redeemSetup(t, f.hostSetupToken(t, principalID)).Token
			}
			secret := f.enrolOperator(t, principalID)
			done := keptSignInAs(t, f, name, password, secret)
			tok, route, body := done.Token, tt.route, ""
			const replacement = "another passphrase for this test"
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
				tok = setupToken
				body = inviteJSON(t, schema.SetPasswordRequestV1{Password: replacement})
			case "operator demotion":
				tok = f.rootTok
				route = fmt.Sprintf(route, principalID)
				body = inviteJSON(t, schema.RoleChangeRequestV1{Role: schema.RoleMember})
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
				if tt.name == "operator demotion" {
					change := decodeBody[schema.RoleChangeResponseV1](t, rec)
					if change.Principal.Role != schema.RoleMember || change.CredentialsRevoked != 1 {
						t.Errorf("demotion returned %+v, want member and one revoked credential", change)
					}
					if got := f.status(t, f.aliceTok); got != http.StatusOK {
						t.Errorf("ordinary credential after demotion = %d, want 200", got)
					}
				}
			}
			if got := f.status(t, done.Token); got != http.StatusUnauthorized {
				t.Errorf("kept session after revocation = %d", got)
			}
			if tt.name == "password replacement" {
				f.rootChallenge(t, replacement, "")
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
