package server

import (
	"context"
	"database/sql"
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

// ADR-012 amendment "Operators sign in like members" (issue #3093): on a
// server that does not require an operator's authenticator, an operator
// signs in, stays signed in and proves themself exactly as a member does.
// `required` keeps today's rules; the tests of those are unchanged.

// memberStyle reports whether c is the credential a member's sign-in earns:
// renewable, "password sign-in", with no idle bound and not kept.
func memberStyle(c *schema.CredentialV1) bool {
	return c != nil && c.Label == store.PasswordSignInLabel && c.Renews && c.IdleExpiresAt == nil &&
		(c.Kept == nil || !*c.Kept)
}

// optionalLogin signs root in on a server where password-only is allowed:
// with the password alone when root has no authenticator, else through the
// code step. Every login names client, keep and device as given.
func optionalLogin(t *testing.T, f *operatorFixture, secret []byte, client string, keep bool) schema.LoginResponseV1 {
	t.Helper()
	rec := f.send(t, "POST", "/v1/login", "", inviteJSON(t, schema.LoginRequestV1{
		Name: "root", Password: rootPassword, Client: client, Keep: keep, DeviceName: map[bool]string{true: keptTestDevice}[keep],
	}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body)
	}
	resp := decodeBody[schema.LoginResponseV1](t, rec)
	if secret == nil {
		return resp
	}
	if resp.Next != schema.LoginNextTOTP {
		t.Fatalf("an enrolled operator got %+v, want the code step", resp)
	}
	rec = f.send(t, "POST", "/v1/login/totp", "", inviteJSON(t, schema.TOTPLoginRequestV1{
		Challenge: resp.Challenge, Code: f.code(secret), Client: client, Keep: keep, DeviceName: map[bool]string{true: keptTestDevice}[keep],
	}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login/totp = %d %s", rec.Code, rec.Body)
	}
	f.nextStep()
	return decodeBody[schema.LoginResponseV1](t, rec)
}

// Item 1: every client, kept or not, enrolled or not, gets the member's
// credential with the member's lifetime; on `required` the code step still
// gives the operator's session or kept sign-in.
func TestOperatorSignsInAsAMember(t *testing.T) {
	clients := []struct {
		name   string
		client string
		keep   bool
	}{
		{"browser", "", false},
		{"desktop, no keep", schema.SignInClientDesktop, false},
		{"desktop, keep", schema.SignInClientDesktop, true},
		{"android, keep", schema.SignInClientAndroid, true},
	}
	for _, settings := range []struct {
		name string
		mode serverSettings
	}{{"default", normalDefault}, {"optional", normalOptional}, {"temporary", temporary}} {
		for _, enrolled := range []bool{false, true} {
			for _, c := range clients {
				t.Run(fmt.Sprintf("%s, enrolled=%t, %s", settings.name, enrolled, c.name), func(t *testing.T) {
					f := newModeFixture(t, settings.mode)
					var secret []byte
					if enrolled {
						secret = f.enrolOperator(t, f.root.ID)
					}
					resp := optionalLogin(t, f, secret, c.client, c.keep)
					if resp.Next != schema.LoginNextSignedIn || !memberStyle(resp.Credential) {
						t.Fatalf("sign-in = %+v, want a member's credential", resp.Credential)
					}
					want := f.srv.now().Add(schema.DefaultInviteCredentialLifetimeSeconds * time.Second)
					if enrolled {
						// The code step moved the clock on by one step.
						want = want.Add(-schema.TOTPPeriodSeconds * time.Second)
					}
					if got := resp.Credential.ExpiresAt; got == nil || !got.Time().Equal(want.Truncate(time.Millisecond)) {
						t.Errorf("expires %v, want the member's default %v", got, want)
					}
					auth := f.whoamiAuth(t, resp.Token)
					if auth == nil || auth.Kept || auth.Scope != schema.CredentialScopeFull || auth.TOTPEnrolled != enrolled {
						t.Errorf("whoami auth = %+v", auth)
					}
				})
			}
		}
	}
	t.Run("required keeps the operator's session and kept sign-in", func(t *testing.T) {
		f := newModeFixture(t, normalRequired)
		secret := f.enrolOperator(t, f.root.ID)
		if got := optionalLogin(t, f, secret, "", false).Credential; got.Label != store.OperatorSessionLabel {
			t.Errorf("browser sign-in = %+v, want the operator session", got)
		}
		if got := optionalLogin(t, f, secret, schema.SignInClientDesktop, true).Credential; got.Kept == nil || !*got.Kept {
			t.Errorf("desktop keep = %+v, want a kept sign-in", got)
		}
	})
}

// No proof on servers that are not `required` (issue #3093): no route of
// the recent-auth class asks anyone, operator or member, for one, whatever
// its rule. Authorization is unchanged: a member without the right is still
// refused, just not with reauth_required. `required` keeps today's class.
func TestNoRecentAuthOutsideRequired(t *testing.T) {
	type route func(t *testing.T, f *operatorFixture, token string) *httptest.ResponseRecorder
	invite := func(t *testing.T, f *operatorFixture, token string) *httptest.ResponseRecorder {
		return f.send(t, "POST", "/v2/invites", token, `{"kind":"member"}`, "")
	}
	revokeOwn := func(t *testing.T, f *operatorFixture, token string) *httptest.ResponseRecorder {
		return f.send(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials/revoke-all", f.root.ID), token, "", "")
	}
	revokeAlice := func(t *testing.T, f *operatorFixture, token string) *httptest.ResponseRecorder {
		return f.send(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials/revoke-all", f.alice.ID), token, "", "")
	}
	always := func(t *testing.T, f *operatorFixture, token string) *httptest.ResponseRecorder {
		return f.sensitive(t, token)
	}
	export := func(t *testing.T, f *operatorFixture, token string) *httptest.ResponseRecorder {
		return f.send(t, "GET", "/v1/audit", token, "", "")
	}
	for _, tt := range []struct {
		name   string
		mode   serverSettings
		member bool // alice's password sign-in, else root's
		route  route
		gated  bool // 403 reauth_required
	}{
		{"default, member link (reauthOperatorsUnlessLimited)", normalDefault, false, invite, false},
		{"optional, sign out everywhere, own (reauthOnOthers)", normalOptional, false, revokeOwn, false},
		{"optional, sign out everywhere, someone else's (reauthOnOthers)", normalOptional, false, revokeAlice, false},
		{"optional, a credential for alice (reauthAlways)", normalOptional, false, always, false},
		{"temporary, a credential for alice (reauthAlways)", temporary, false, always, false},
		{"optional, audit export (reauthNonOwners)", normalOptional, false, export, false},
		{"optional, member audit export without the right (reauthNonOwners)", normalOptional, true, export, false},
		{"optional, member without the right (reauthAlways)", normalOptional, true, always, false},
		{"required, member link", normalRequired, false, invite, true},
		{"required, someone else's sign-ins", normalRequired, false, revokeAlice, true},
		{"required, reauthAlways", normalRequired, false, always, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newModeFixture(t, tt.mode)
			var token string
			switch {
			case tt.member:
				rec := f.login(t, "alice", alicePassword, "")
				if rec.Code != http.StatusOK {
					t.Fatalf("alice login = %d %s", rec.Code, rec.Body)
				}
				token = decodeBody[schema.LoginResponseV1](t, rec).Token
			case tt.mode == normalRequired:
				secret := f.enrolOperator(t, f.root.ID)
				_, token = f.operatorSession(t, secret)
				// Past the sign-in's own proof.
				f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
			default:
				token = optionalLogin(t, f, nil, "", false).Token
			}
			rec := tt.route(t, f, token)
			gated := rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), schema.ErrorCodeReauthRequired)
			if gated != tt.gated {
				t.Fatalf("route = %d %s, want gated %t", rec.Code, rec.Body, tt.gated)
			}
			if !tt.gated && !tt.member && rec.Code >= 300 {
				t.Errorf("an operator with no proof got %d %s", rec.Code, rec.Body)
			}
			if tt.member && rec.Code != http.StatusForbidden {
				t.Errorf("a member without the right got %d %s, want 403", rec.Code, rec.Body)
			}
		})
	}
}

// What stays on every server (ADR-012 amendment, final text): an enrolled
// operator gives the code to re-authenticate and to change the password;
// one with no authenticator uses the password alone where password-only is
// allowed.
func TestEnrolledOperatorStillGivesTheCode(t *testing.T) {
	for _, tt := range []struct {
		name string
		mode serverSettings
	}{{"optional", normalOptional}, {"temporary", temporary}, {"required", normalRequired}} {
		t.Run(tt.name, func(t *testing.T) {
			f := newModeFixture(t, tt.mode)
			secret := f.enrolOperator(t, f.root.ID)
			resp := optionalLogin(t, f, secret, "", false)
			assertErrorBody(t, f.reauthOp(t, resp.Token, rootPassword, ""), http.StatusUnauthorized, schema.ErrorCodeAuthFailed)
			if rec := f.reauthOp(t, resp.Token, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
				t.Errorf("reauth with the code = %d %s", rec.Code, rec.Body)
			}
			f.nextStep()
			change := func(code string) *httptest.ResponseRecorder {
				body := inviteJSON(t, schema.ChangePasswordRequestV1{Current: rootPassword, Password: "a brand new and long passphrase", Code: code})
				return f.send(t, "PUT", "/v1/password/mine", resp.Token, body, "")
			}
			assertErrorBody(t, change(""), http.StatusUnauthorized, schema.ErrorCodeAuthFailed)
			if rec := change(f.code(secret)); rec.Code != http.StatusOK {
				t.Errorf("change with the code = %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// The proofs outside recentAuthRoutes stay on every server (ADR-012
// amendment item 2): generating recovery codes still needs a recent proof
// from POST /v1/reauth, with the password alone for an operator with no
// authenticator where password-only is allowed, and with the code for an
// enrolled one.
func TestRecoveryCodesStillNeedAProof(t *testing.T) {
	for _, tt := range []struct {
		name     string
		enrolled bool
	}{{"no authenticator", false}, {"enrolled", true}} {
		t.Run(tt.name, func(t *testing.T) {
			f := newModeFixture(t, normalOptional)
			var secret []byte
			if tt.enrolled {
				secret = f.enrolOperator(t, f.root.ID)
			}
			tok := optionalLogin(t, f, secret, "", false).Token
			// Past any proof the sign-in itself made.
			f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
			generate := func() *httptest.ResponseRecorder {
				return f.send(t, "POST", "/v1/password/recovery/codes", tok, "", "")
			}
			assertErrorBody(t, generate(), http.StatusForbidden, schema.ErrorCodeReauthRequired)
			code := ""
			if tt.enrolled {
				assertErrorBody(t, f.reauthOp(t, tok, rootPassword, ""), http.StatusUnauthorized, schema.ErrorCodeAuthFailed)
				code = f.code(secret)
			}
			if rec := f.reauthOp(t, tok, rootPassword, code); rec.Code != http.StatusOK {
				t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
			}
			if rec := generate(); rec.Code != http.StatusOK {
				t.Errorf("recovery codes after the proof = %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// Every other way to a credential still excludes operators where they sign
// in as members do (ADR-012 amendment item 1): a sign-in link made for an
// operator, and a device link made by one, are refused.
func TestOperatorsStillExcludedFromLinks(t *testing.T) {
	f := newModeFixture(t, normalOptional)
	tok := optionalLogin(t, f, nil, "", false).Token
	// root signs in as an operator; bob, another operator, is the target.
	ctx := context.Background()
	bob, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "bob")
	if err != nil {
		t.Fatal(err)
	}
	no := false
	if _, err := f.srv.store.SetRole(ctx, "system", f.root.ID, bob.ID, store.RoleOperator, &no); err != nil {
		t.Fatal(err)
	}
	rec := f.send(t, "POST", fmt.Sprintf("/v1/principals/%d/sign-in-links", bob.ID), tok, "{}", "")
	if rec.Code < 400 {
		t.Errorf("a sign-in link for an operator = %d %s, want refused", rec.Code, rec.Body)
	}
	rec = f.send(t, "POST", "/v1/sign-in-links/mine", tok, "{}", "")
	if rec.Code < 400 {
		t.Errorf("an operator's device link = %d %s, want refused", rec.Code, rec.Body)
	}
	for _, e := range auditRows(t, f.authFixture, store.AuditSignInLinkCreated) {
		t.Errorf("a link was made: %+v", e)
	}
}

// Item 3: enrolling from Settings needs no proof but the password in the
// confirmation; it keeps the session that confirmed, revokes the operator's
// other sign-ins (not scripts), writes the in-app notice, and from then on
// the operator gives a code at sign-in. `required` keeps setup on the host.
func TestOperatorEnrolsFromSettings(t *testing.T) {
	t.Run("required keeps setup on the host", func(t *testing.T) {
		f := newModeFixture(t, normalRequired)
		secret := f.enrolOperator(t, f.root.ID)
		_, tok := f.operatorSession(t, secret)
		assertErrorBody(t, f.send(t, "POST", "/v1/totp/enroll", tok, "", ""), http.StatusForbidden, schema.ErrorCodeSetupOnHost)
	})
	for _, tt := range []struct {
		name     string
		password string
		wantCode int
		wantErr  string
	}{
		{"enrolled", rootPassword, http.StatusNoContent, ""},
		{"no password", "", http.StatusBadRequest, "invalid_request"},
		{"wrong password", "not the operator's passphrase", http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newModeFixture(t, normalOptional)
			tok := optionalLogin(t, f, nil, "", false).Token
			other := optionalLogin(t, f, nil, schema.SignInClientDesktop, false).Token
			_, script := mustCredential(t, f.authFixture, f.root.ID, nil)

			secret := f.enroll(t, tok)
			body := inviteJSON(t, schema.ConfirmTOTPRequestV1{Code: f.code(secret), Password: tt.password})
			rec := f.send(t, "POST", "/v1/totp/confirm", tok, body, "")
			if tt.wantErr != "" {
				assertErrorBody(t, rec, tt.wantCode, tt.wantErr)
				if f.status(t, other) != http.StatusOK {
					t.Error("a refused enrolment signed another sign-in out")
				}
				if a := f.whoamiAuth(t, tok); a.TOTPEnrolled {
					t.Error("a refused enrolment enrolled")
				}
				return
			}
			if rec.Code != tt.wantCode {
				t.Fatalf("confirm = %d %s", rec.Code, rec.Body)
			}
			f.nextStep()
			if f.status(t, tok) != http.StatusOK {
				t.Error("the session that confirmed was signed out")
			}
			if f.status(t, other) != http.StatusUnauthorized {
				t.Error("another sign-in outlived the enrolment")
			}
			if f.status(t, script) != http.StatusOK {
				t.Error("a script credential was revoked by the enrolment")
			}
			if a := f.whoamiAuth(t, tok); a == nil || !a.TOTPEnrolled {
				t.Errorf("whoami after enrolment = %+v", a)
			}
			notices := decodeBody[schema.ListAccountNoticesResponseV1](t, f.send(t, "GET", "/v1/notices/mine", tok, "", "")).Notices
			if !slices.ContainsFunc(notices, func(n schema.AccountNoticeV1) bool { return n.Kind == schema.AccountNoticeKindTwoFactorEnrolled }) {
				t.Errorf("notices = %+v, want two_factor_enrolled", notices)
			}
			rows := auditRows(t, f.authFixture, store.AuditTOTPEnrolled)
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "sign_ins_revoked=1") || strings.Contains(rows[0].Detail, rootPassword) {
				t.Errorf("totp_enrolled rows = %+v", rows)
			}
			if resp := decodeBody[schema.LoginResponseV1](t, f.login(t, "root", rootPassword, "")); resp.Next != schema.LoginNextTOTP {
				t.Errorf("sign-in after enrolment = %+v, want the code step", resp)
			}
		})
	}
}

// Item 3: removing two-factor needs the password and a current code in the
// request, and is refused on `required`.
func TestRemoveTOTP(t *testing.T) {
	type setup struct {
		f       *operatorFixture
		secret  []byte
		tok     string
		other   string
		script  string
		request schema.RemoveTOTPRequestV1
	}
	for _, tt := range []struct {
		name     string
		mode     serverSettings
		enrolled bool
		edit     func(s *setup)
		wantCode int
		wantErr  string
	}{
		{"removed", normalOptional, true, nil, http.StatusOK, ""},
		{"wrong code", normalOptional, true, func(s *setup) { s.request.Code = wrongCode(s.request.Code) }, http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
		{"wrong password", normalOptional, true, func(s *setup) { s.request.Password = "not the operator's passphrase" }, http.StatusUnauthorized, schema.ErrorCodeAuthFailed},
		{"no code", normalOptional, true, func(s *setup) { s.request.Code = "" }, http.StatusBadRequest, "invalid_request"},
		{"not enrolled", normalOptional, false, nil, http.StatusConflict, schema.ErrorCodeTOTPNotEnrolled},
		{"required", normalRequired, true, nil, http.StatusForbidden, "forbidden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &setup{f: newModeFixture(t, tt.mode)}
			f := s.f
			if tt.enrolled {
				s.secret = f.enrolOperator(t, f.root.ID)
				s.tok = optionalLogin(t, f, s.secret, "", false).Token
				s.other = optionalLogin(t, f, s.secret, schema.SignInClientDesktop, true).Token
				s.request = schema.RemoveTOTPRequestV1{Password: rootPassword, Code: f.code(s.secret)}
			} else {
				s.tok = optionalLogin(t, f, nil, "", false).Token
				s.other = optionalLogin(t, f, nil, schema.SignInClientDesktop, false).Token
				s.request = schema.RemoveTOTPRequestV1{Password: rootPassword, Code: "123456"}
			}
			_, s.script = mustCredential(t, f.authFixture, f.root.ID, nil)
			if tt.edit != nil {
				tt.edit(s)
			}
			rec := f.send(t, "POST", "/v1/totp/remove", s.tok, inviteJSON(t, s.request), "")
			if tt.wantErr != "" {
				assertErrorBody(t, rec, tt.wantCode, tt.wantErr)
				if f.status(t, s.other) != http.StatusOK {
					t.Error("a refused removal signed another sign-in out")
				}
				if a := f.whoamiAuth(t, s.tok); a.TOTPEnrolled != tt.enrolled {
					t.Errorf("a refused removal changed the enrolment: %+v", a)
				}
				return
			}
			if rec.Code != tt.wantCode || decodeBody[schema.RemoveTOTPResponseV1](t, rec).Revoked != 1 {
				t.Fatalf("remove = %d %s, want one other sign-in revoked", rec.Code, rec.Body)
			}
			if f.status(t, s.tok) != http.StatusOK || f.status(t, s.other) != http.StatusUnauthorized || f.status(t, s.script) != http.StatusOK {
				t.Error("want the calling session and the script credential live and the other sign-in revoked")
			}
			if a := f.whoamiAuth(t, s.tok); a.TOTPEnrolled || a.RecentAuthUntil != nil {
				t.Errorf("whoami after removal = %+v", a)
			}
			notices := decodeBody[schema.ListAccountNoticesResponseV1](t, f.send(t, "GET", "/v1/notices/mine", s.tok, "", "")).Notices
			if !slices.ContainsFunc(notices, func(n schema.AccountNoticeV1) bool { return n.Kind == schema.AccountNoticeKindTwoFactorRemoved }) {
				t.Errorf("notices = %+v, want two_factor_removed", notices)
			}
			rows := auditRows(t, f.authFixture, store.AuditTOTPRemoved)
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "sign_ins_revoked=1") ||
				strings.Contains(rows[0].Detail, rootPassword) || strings.Contains(rows[0].Detail, s.request.Code) {
				t.Errorf("totp_removed rows = %+v", rows)
			}
			if resp := decodeBody[schema.LoginResponseV1](t, f.login(t, "root", rootPassword, "")); resp.Next != schema.LoginNextSignedIn {
				t.Errorf("sign-in after removal = %+v, want the password alone", resp)
			}
		})
	}
}

// wrongCode is a TOTP code that is not code.
func wrongCode(code string) string {
	if code == "000000" {
		return "111111"
	}
	return "000000"
}

// TestOperatorDecisionWithoutProofFullChain is CLAUDE.md rule 3 for issue
// #3093: request -> notify -> resolve -> audit, decided by an operator with
// no recent proof once the server allows password-only (decision B goes).
// The operator's kept sign-in was minted while the server required the
// code; the restart to optional revokes it not (Q22), and it decides with no
// proof. On `required` the same sign-in is refused without one.
func TestOperatorDecisionWithoutProofFullChain(t *testing.T) {
	for _, tt := range []struct {
		name string
		// configOptional is this process's CONCHD_OPERATOR_TOTP=optional;
		// storeOptional what the last start recorded. Operators decide as
		// members only where both say so (issue #3093): a store flag
		// written by another process on the same data directory does not
		// lift this one's required.
		configOptional, storeOptional bool
		gated                         bool
	}{
		{"optional, ordinary approval", true, true, false},
		{"optional, admin approval", true, true, true},
		{"required, ordinary approval", false, false, false},
		{"config required, store optional, ordinary approval", false, true, false},
		{"config required, store optional, admin approval", false, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			ntfy := newNtfyRecorder(t)
			cfg := Config{Ntfy: approvals.NtfyConfig{
				Server: ntfy.srv.URL, ApprovalsTopic: "approvals", UrgentTopic: "urgent", Timeout: time.Second,
			}}
			if tt.configOptional {
				cfg.OperatorTOTP = store.OperatorTOTPOptional
			} else {
				cfg.OperatorTOTP = store.OperatorTOTPRequired
			}
			k := newKeptDecisionFixture(t, cfg)
			// Minted under the store's required flag.
			if _, err := k.srv.store.StartMode(ctx, store.ModeNormal, false, k.srv.now()); err != nil {
				t.Fatal(err)
			}
			keptTok := keptSignIn(t, k.operatorFixture, k.secret).Token
			restart, err := k.srv.store.StartMode(ctx, store.ModeNormal, tt.storeOptional, k.srv.now())
			if err != nil {
				t.Fatal(err)
			}
			if restart.KeptSignInsRevoked != 0 {
				t.Fatalf("the restart revoked %d kept sign-ins, want none (Q22)", restart.KeptSignInsRevoked)
			}
			asMembers := tt.configOptional && tt.storeOptional

			// Request and notify.
			id, option := k.ordinary(t), "approve"
			if tt.gated {
				id, option = k.gated(t), "run"
			}
			ntfy.waitFor(t, 1)

			rec := k.decide(t, id, keptTok, option)
			if !asMembers {
				assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeReauthRequired)
				if a, err := k.srv.store.ApprovalByID(ctx, id); err != nil || a.State != schema.ApprovalStatePending {
					t.Fatalf("after the refusal: %s, %v", a.State, err)
				}
				if got := k.reauthDenials(t, k.root.ID); got == 0 {
					t.Errorf("the refusal was not audited")
				}
				// With the code's proof the same sign-in resolves it.
				k.reauth(t, keptTok)
				rec = k.decide(t, id, keptTok, option)
			}
			// Resolve.
			if rec.Code != http.StatusOK || decodeBody[schema.CastDecisionResponseV1](t, rec).State != schema.ApprovalStateResolved {
				t.Fatalf("decision = %d %s", rec.Code, rec.Body)
			}
			if a := k.whoamiAuth(t, keptTok); asMembers && a.RecentAuthUntil != nil {
				t.Errorf("the decision was made under a proof: %+v", a)
			}
			ntfy.waitFor(t, 2)

			// Audit: the whole chain on the approval.
			operator := fmt.Sprintf("principal:%d", k.root.ID)
			requester := fmt.Sprintf("principal:%d", k.alice.ID)
			if tt.gated {
				requester = fmt.Sprintf("principal:%d", k.bot.ID)
			}
			subject := fmt.Sprintf("approval:%d", id)
			var chain, cast []string
			for _, e := range k.audit(t) {
				if e.Subject == subject {
					chain = append(chain, e.Action+" "+e.Actor)
					if e.Action == store.AuditDecisionCast {
						cast = append(cast, e.Detail)
					}
				}
			}
			for _, want := range []string{
				store.AuditApprovalCreated + " " + requester,
				approvals.AuditNotifySent + " system",
				store.AuditDecisionCast + " " + operator,
				store.AuditApprovalResolved + " system",
			} {
				if !slices.Contains(chain, want) {
					t.Errorf("audit chain %q lacks %q", chain, want)
				}
			}
			if len(cast) != 1 || strings.Contains(cast[0], "proof_since=") == asMembers {
				t.Errorf("decision_cast details %q: want one, with proof_since=%t", cast, !asMembers)
			}
			if got := k.reauthDenials(t, k.root.ID); asMembers && got != 0 {
				t.Errorf("recent-auth refusals audited = %d, want none", got)
			}
		})
	}
}

// TestRecentAuthClassUnderBothSettings runs every route of recentAuthRoutes
// through the gate, for a member and an operator holding a sign-in session
// with no proof (issue #3093): where the host requires the authenticator
// the class asks as it always has; on optional and temporary servers no
// route asks anyone.
func TestRecentAuthClassUnderBothSettings(t *testing.T) {
	for _, tt := range []struct {
		name string
		mode serverSettings
		open bool
	}{{"required", normalRequired, false}, {"optional", normalOptional, true}, {"temporary", temporary, true}} {
		t.Run(tt.name, func(t *testing.T) {
			f := newModeFixture(t, tt.mode)
			for pattern, rule := range recentAuthRoutes {
				for _, who := range []store.Principal{f.root, f.alice} {
					passed := false
					gate := f.srv.recentAuthGate(rule, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { passed = true }))
					req := httptest.NewRequest(routeMethod(pattern), "/", nil)
					// Someone else's id, so reauthOnOthers applies.
					req.SetPathValue("id", "999999")
					ctx := withRequestCredential(withCaller(req.Context(), who), store.RequestCredential{ID: 1, Scope: schema.CredentialScopeFull, Session: true})
					gate.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
					if tt.open && !passed {
						t.Errorf("%s %s (rule %d): asked for a proof on a server that is not required", who.Name, pattern, rule)
					}
					if !tt.open && who.Role == store.RoleOperator && rule != reauthNonOwners && passed {
						t.Errorf("%s %s (rule %d): an operator passed with no proof where the host requires one", who.Name, pattern, rule)
					}
				}
			}
		})
	}
}

// Enrolling through a host setup token (conchd operator setup) ends the
// operator's password-minted sign-ins too (PR #3137 security review): on an
// optional server they are renewable member credentials, and a phished one
// must not outlive the authenticator. Script credentials stay; the notice
// and the audit row say what happened.
func TestOperatorEnrolsThroughSetupTokenEndsSignIns(t *testing.T) {
	f := newModeFixture(t, normalOptional)
	old := optionalLogin(t, f, nil, "", false).Token
	_, script := mustCredential(t, f.authFixture, f.root.ID, nil)

	setup := f.redeemSetup(t, f.hostSetupToken(t, f.root.ID))
	secret := f.enroll(t, setup.Token)
	if rec := f.confirm(t, setup.Token, f.code(secret)); rec.Code != http.StatusNoContent {
		t.Fatalf("confirm = %d %s", rec.Code, rec.Body)
	}
	f.nextStep()
	if got := f.status(t, old); got != http.StatusUnauthorized {
		t.Errorf("the password-only sign-in after a host enrolment = %d, want 401", got)
	}
	if got := f.status(t, script); got != http.StatusOK {
		t.Errorf("a script credential after the enrolment = %d, want 200", got)
	}
	rows := auditRows(t, f.authFixture, store.AuditTOTPEnrolled)
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, "sign_ins_revoked=1") {
		t.Errorf("totp_enrolled rows = %+v", rows)
	}
	notices, err := f.srv.store.ListAccountNotices(context.Background(), f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(notices, func(n schema.AccountNoticeV1) bool { return n.Kind == schema.AccountNoticeKindTwoFactorEnrolled }) {
		t.Errorf("notices = %+v, want two_factor_enrolled", notices)
	}
}

// An operator who enrolled a passkey needs a factor whatever the setting:
// removing the TOTP, which would take the only (two_factor) passkey with
// it, is 409 passkey_last_factor end to end, and nothing changes: the
// authenticator, the passkey and the other sign-in all stay (issue #3084).
func TestRemoveTOTPRefusedForPasskeyEnrolledOperator(t *testing.T) {
	f := newModeFixture(t, normalOptional)
	secret := f.enrolOperator(t, f.root.ID)
	tok := optionalLogin(t, f, secret, "", false).Token
	other := optionalLogin(t, f, secret, schema.SignInClientDesktop, true).Token

	path, ok := testDBPaths.Load(f.srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO passkeys (principal_id, credential_id, rp_id, public_key, algorithm, aaguid, backup_eligible, backed_up,
		        uv_at_registration, label, registered_with, operator_confirmed, created_at)
		 VALUES (?, x'0102', 'chat.example.org', x'01', -7, zeroblob(16), 0, 0, 1, 'key', 'two_factor', 1, 1)`, f.root.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE principals SET passkey_enrolled_at = 1 WHERE id = ?", f.root.ID); err != nil {
		t.Fatal(err)
	}

	rec := f.send(t, "POST", "/v1/totp/remove", tok, inviteJSON(t, schema.RemoveTOTPRequestV1{Password: rootPassword, Code: f.code(secret)}), "")
	assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodePasskeyLastFactor)
	if a := f.whoamiAuth(t, tok); a == nil || !a.TOTPEnrolled {
		t.Errorf("a refused removal removed the authenticator: %+v", a)
	}
	if f.status(t, other) != http.StatusOK {
		t.Error("a refused removal signed another sign-in out")
	}
	var live int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM passkeys WHERE principal_id = ? AND removed_at IS NULL", f.root.ID).Scan(&live); err != nil || live != 1 {
		t.Errorf("live passkeys = %d, %v, want the one kept", live, err)
	}
	if rows := auditRows(t, f.authFixture, store.AuditTOTPRemoved); len(rows) != 0 {
		t.Errorf("totp_removed rows = %+v, want none", rows)
	}
}
