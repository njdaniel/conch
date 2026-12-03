package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

const (
	recoveryQueuePath = "/v1/password/recovery/requests"
	recoveryHelpPath  = "/v1/password/recovery/instructions"
)

func submitRecovery(t *testing.T, f *inviteFixture, name, address string) *httptest.ResponseRecorder {
	t.Helper()
	return f.send(t, http.MethodPost, recoveryQueuePath, "",
		inviteJSON(t, schema.RequestPasswordRecoveryV1{Name: name}), address)
}

func pendingRecovery(t *testing.T, f *inviteFixture) []schema.RecoveryRequestV1 {
	t.Helper()
	rec := f.do(t, http.MethodGet, recoveryQueuePath, f.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list recovery requests = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.ListRecoveryRequestsResponseV1](t, rec).Requests
}

func TestRecoveryRequestEligibility(t *testing.T) {
	f := newRecoveryFixture(t)
	ctx := context.Background()
	guest := newGuest(t, f.srv, "visitor", time.Hour, 2*time.Hour, f.red.ID)
	if _, err := f.srv.store.DisablePrincipal(ctx, "system", f.wren.ID); err != nil {
		t.Fatal(err)
	}
	hidden, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "concealed-recovery-target")
	if err != nil {
		t.Fatal(err)
	}
	hiddenResult, err := f.srv.store.HidePrincipal(ctx, "system", hidden.ID, store.HideOptions{})
	if err != nil {
		t.Fatal(err)
	}

	p := schema.RequestPasswordRecoveryResponseV1{Message: schema.RecoveryRequestAcknowledgment}
	want := inviteJSON(t, p) + "\n"
	var fastest, slowest time.Duration
	for _, tt := range []struct{ label, name string }{
		{"unknown", "unknown-recovery-target"},
		{"known", "ALICE"},
		{"already pending", f.alice.Name},
		{"operator", f.root.Name},
		{"agent", f.bot.Name},
		{"guest", guest.Principal.Name},
		{"disabled", f.wren.Name},
		{"hidden", hiddenResult.Principal.Name},
	} {
		t.Run(tt.label, func(t *testing.T) {
			start := time.Now()
			rec := submitRecovery(t, f.inviteFixture, tt.name, "192.0.2.42:2314")
			elapsed := time.Since(start)
			if fastest == 0 || elapsed < fastest {
				fastest = elapsed
			}
			slowest = max(slowest, elapsed)
			if rec.Code != http.StatusAccepted || rec.Body.String() != want || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("response = %d %q %v", rec.Code, rec.Body, rec.Header())
			}
		})
	}
	if fastest < recoveryResponseMinimum || slowest-fastest > 250*time.Millisecond {
		t.Errorf("responses took between %s and %s", fastest, slowest)
	}
	rows := pendingRecovery(t, f.inviteFixture)
	if len(rows) != 1 || rows[0].Name != f.alice.Name || rows[0].Address != "192.0.2.42" {
		t.Fatalf("pending = %+v", rows)
	}
	if got := f.queryString(t, "SELECT COUNT(*) FROM password_recovery_requests"); got != "1" {
		t.Errorf("total recorded requests = %s", got)
	}
	var ignored, queued int
	for _, event := range f.audit(t) {
		if event.Action != store.AuditRecoveryRequestReceived {
			continue
		}
		if strings.Contains(event.Detail, "unknown-recovery-target") || strings.Contains(event.Detail, "192.0.2") || event.Actor != "anonymous" {
			t.Errorf("sensitive recovery audit data: %+v", event)
		}
		switch event.Detail {
		case "decision=ignored":
			ignored++
		case "decision=queued":
			queued++
		}
	}
	if ignored != 6 || queued != 1 {
		t.Errorf("audit = %d ignored, %d queued", ignored, queued)
	}
	if rec := f.do(t, http.MethodGet, recoveryHelpPath, "", ""); rec.Code != http.StatusOK ||
		!strings.Contains(decodeBody[schema.RecoveryInstructionsV1](t, rec).OperatorHelp, "conchd operator recover") {
		t.Errorf("public host recovery instructions = %d %s", rec.Code, rec.Body)
	}
}

func TestRecoveryRequestThinsUnknownNameAudit(t *testing.T) {
	f := newLoginFixture(t, Config{})
	want := inviteJSON(t, schema.RequestPasswordRecoveryResponseV1{Message: schema.RecoveryRequestAcknowledgment}) + "\n"
	for i := range 17 {
		name := fmt.Sprintf("unknown-recovery-%d", i)
		address := fmt.Sprintf("192.0.2.%d:2314", i%2+1)
		if rec := submitRecovery(t, f.inviteFixture, name, address); rec.Code != http.StatusAccepted || rec.Body.String() != want {
			t.Fatalf("request %d = %d %s", i, rec.Code, rec.Body)
		}
	}
	var initial, thinned int
	for _, event := range f.audit(t) {
		if event.Action != store.AuditRecoveryRequestReceived {
			continue
		}
		if event.Actor != "anonymous" || event.Subject != "recovery_requests" {
			t.Errorf("unexpected recovery audit actor or subject: %+v", event)
		}
		switch event.Detail {
		case "decision=ignored":
			initial++
		case "decision=ignored count=16":
			thinned++
		default:
			t.Errorf("unexpected recovery audit detail: %q", event.Detail)
		}
	}
	if initial != 8 || thinned != 1 {
		t.Errorf("ignored recovery audit = %d initial rows and %d thinned rows, want 8 and 1", initial, thinned)
	}
}

func TestRecoveryRequestPadsAfterHashPoolWait(t *testing.T) {
	f := newLoginFixture(t, Config{})
	pool := newHashPool("anonymous", 1, 1, hashPoolMaxWait)
	f.srv.passwords.anonymous = pool
	pool.slots <- struct{}{}
	var release sync.Once
	releaseSlot := func() { release.Do(func() { <-pool.slots }) }
	var wg sync.WaitGroup
	defer wg.Wait()
	defer releaseSlot()
	done := make(chan time.Time, 1)
	var rec *httptest.ResponseRecorder
	wg.Go(func() {
		rec = submitRecovery(t, f.inviteFixture, f.alice.Name, "")
		done <- time.Now()
	})
	waitFor(t, "recovery request to queue for hashing", func() bool {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		return pool.waiting == 1
	})
	time.Sleep(recoveryResponseMinimum)
	releasedAt := time.Now()
	releaseSlot()
	if elapsed := (<-done).Sub(releasedAt); elapsed < recoveryResponseMinimum {
		t.Errorf("response followed release of hash slot by %s, want at least %s", elapsed, recoveryResponseMinimum)
	}
	if rec.Code != http.StatusAccepted {
		t.Errorf("request = %d %s", rec.Code, rec.Body)
	}
}

func TestRecoveryRequestLimits(t *testing.T) {
	for _, tt := range []struct {
		label string
		limit inviteLimit
		input func(int) (string, string)
	}{
		{"per address", recoveryPerAddress, func(i int) (string, string) {
			return fmt.Sprintf("unknown-%d", i), "192.0.2.1:1000"
		}},
		{"per normalized known name", recoveryPerName, func(i int) (string, string) {
			return []string{"Alice", "ALICE", "alice", "alice"}[i], fmt.Sprintf("192.0.2.%d:1000", i+1)
		}},
		{"per normalized unknown name", recoveryPerName, func(i int) (string, string) {
			return []string{"Unknown", "UNKNOWN", "unknown", "unknown"}[i], fmt.Sprintf("192.0.2.%d:1000", i+1)
		}},
		{"server wide", recoveryPerServer, func(i int) (string, string) {
			return fmt.Sprintf("unknown-%d", i), fmt.Sprintf("192.0.2.%d:1000", i+1)
		}},
	} {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			f := newInviteFixture(t, Config{})
			for i := 0; i < tt.limit.burst; i++ {
				name, addr := tt.input(i)
				if rec := submitRecovery(t, f, name, addr); rec.Code != http.StatusAccepted {
					t.Fatalf("attempt %d = %d %s", i, rec.Code, rec.Body)
				}
			}
			name, addr := tt.input(tt.limit.burst)
			rec := submitRecovery(t, f, name, addr)
			assertErrorBody(t, rec, http.StatusTooManyRequests, "rate_limited")
			if rec.Header().Get("Retry-After") == "" {
				t.Error("missing Retry-After")
			}
			row, err := f.srv.store.LastAuditEvent(context.Background(), "recovery_request_rate_limited")
			if err != nil || !strings.Contains(row.Detail, "reason="+tt.limit.name+" ") {
				t.Errorf("rate limit audit = %+v, %v", row, err)
			}
			f.advance(tt.limit.window)
			if rec := submitRecovery(t, f, name, addr); rec.Code != http.StatusAccepted {
				t.Errorf("refilled limit = %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestRecoveryOperatorAuthority(t *testing.T) {
	f := newRecoveryFixture(t)
	ctx := context.Background()
	guest := newGuest(t, f.srv, "visitor", time.Hour, 2*time.Hour, f.red.ID)
	_, actAs, err := f.srv.store.CreateCredential(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.alice.ID, "act-as recovery test", nil)
	if err != nil {
		t.Fatal(err)
	}
	revokedID, revoked := f.session(t, f.root.ID)
	if err := f.srv.store.RevokeCredential(ctx, "system", revokedID); err != nil {
		t.Fatal(err)
	}
	delegate, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "recovery-delegate")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, delegate.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	delegateID, delegateToken := f.session(t, delegate.ID)
	rootID, rootSession := f.session(t, f.root.ID)
	setProof := func(id int64, until time.Time) {
		f.exec(t, "UPDATE credentials SET recent_auth_until = ? WHERE id = ?", until.UnixMilli(), id)
	}
	setProof(delegateID, f.srv.now().Add(time.Minute))
	if rec := submitRecovery(t, f.inviteFixture, f.alice.Name, ""); rec.Code != http.StatusAccepted {
		t.Fatalf("submit recovery = %d %s", rec.Code, rec.Body)
	}
	pending := pendingRecovery(t, f.inviteFixture)
	if len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	path := fmt.Sprintf("%s/%d", recoveryQueuePath, pending[0].ID)
	for _, tt := range []struct {
		label, token string
		code         string
		status       int
	}{
		{"anonymous", "", "unauthenticated", 401},
		{"member", f.aliceTok, "forbidden", 403},
		{"agent", f.botTok, "forbidden", 403},
		{"guest", guest.Token, "forbidden", 403},
		{"act-as member", actAs, "forbidden", 403},
		{"revoked operator", revoked, "unauthenticated", 401},
	} {
		t.Run(tt.label, func(t *testing.T) {
			assertErrorBody(t, f.do(t, http.MethodGet, recoveryQueuePath, tt.token, ""), tt.status, tt.code)
			assertErrorBody(t, f.do(t, http.MethodPost, path+"/issue", tt.token, ""), tt.status, tt.code)
			assertErrorBody(t, f.do(t, http.MethodDelete, path, tt.token, ""), tt.status, tt.code)
		})
	}
	for _, tt := range []struct {
		label, token string
		proofUntil   time.Time
	}{
		{"no proof", rootSession, time.Time{}},
		{"expired proof", rootSession, f.srv.now()},
	} {
		t.Run(tt.label, func(t *testing.T) {
			if !tt.proofUntil.IsZero() {
				setProof(rootID, tt.proofUntil)
			}
			if rec := f.do(t, http.MethodGet, recoveryQueuePath, tt.token, ""); rec.Code != http.StatusOK {
				t.Errorf("list without recent auth = %d %s", rec.Code, rec.Body)
			}
			assertErrorBody(t, f.do(t, http.MethodPost, path+"/issue", tt.token, ""), http.StatusForbidden, schema.ErrorCodeReauthRequired)
		})
	}
	if rec := f.do(t, http.MethodGet, recoveryQueuePath, delegateToken, ""); rec.Code != http.StatusOK {
		t.Fatalf("list as eligible delegate = %d %s", rec.Code, rec.Body)
	}
	cut := f.do(t, http.MethodGet, "/v1/permissions", f.rootTok, "")
	doc := decodeBody[schema.PermissionsResponseV1](t, cut)
	if rec := f.do(t, http.MethodPut, "/v1/permissions", f.rootTok, inviteJSON(t, schema.PutPermissionsRequestV1{
		Revision: doc.Revision, Changes: []schema.PermissionChangeV1{{Permission: schema.PermActAsMembers, Role: schema.PermissionRoleOperator, Granted: false}},
	})); rec.Code != http.StatusOK {
		t.Fatalf("cut permission = %d %s", rec.Code, rec.Body)
	}
	assertErrorBody(t, f.do(t, http.MethodGet, recoveryQueuePath, delegateToken, ""), http.StatusForbidden, schema.ErrorCodePermissionDenied)
	assertErrorBody(t, f.do(t, http.MethodPost, path+"/issue", delegateToken, ""), http.StatusForbidden, schema.ErrorCodePermissionDenied)
	assertErrorBody(t, f.do(t, http.MethodDelete, path, delegateToken, ""), http.StatusForbidden, schema.ErrorCodePermissionDenied)
	setProof(rootID, f.srv.now().Add(time.Minute))
	if rec := f.do(t, http.MethodPost, path+"/issue", rootSession, ""); rec.Code != http.StatusCreated {
		t.Fatalf("operator with proof = %d %s", rec.Code, rec.Body)
	}

	if rec := submitRecovery(t, f.inviteFixture, f.wren.Name, ""); rec.Code != http.StatusAccepted {
		t.Fatalf("submit recovery = %d %s", rec.Code, rec.Body)
	}
	delegateNotices, err := f.srv.store.ListAccountNotices(ctx, delegate.ID)
	if err != nil || len(delegateNotices) != 0 {
		t.Errorf("delegate notices after permission cut = %+v, %v", delegateNotices, err)
	}
	if pending = pendingRecovery(t, f.inviteFixture); len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	path = fmt.Sprintf("%s/%d", recoveryQueuePath, pending[0].ID)
	if _, err := f.srv.store.DisablePrincipal(ctx, "system", f.wren.ID); err != nil {
		t.Fatal(err)
	}
	assertErrorBody(t, f.do(t, http.MethodPost, path+"/issue", rootSession, ""), http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound)
	setProof(rootID, f.srv.now()) // Dismissal only affects the queue.
	if rec := f.do(t, http.MethodDelete, path, rootSession, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("dismiss without recent auth = %d %s", rec.Code, rec.Body)
	}
	assertErrorBody(t, f.do(t, http.MethodDelete, path, rootSession, ""), http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound)
	if rows := pendingRecovery(t, f.inviteFixture); rows == nil || len(rows) != 0 {
		t.Errorf("pending after dismissal = %+v, want empty slice", rows)
	}
	for _, action := range []string{store.AuditRecoveryRequestsListed, store.AuditRecoveryRequestIssued, store.AuditRecoveryRequestDismissed} {
		if _, err := f.srv.store.LastAuditEvent(ctx, action); err != nil {
			t.Errorf("missing %s: %v", action, err)
		}
	}
}

func TestRecoveryRequestIssuesOneOrdinaryResetLink(t *testing.T) {
	f := newRecoveryFixture(t)
	ctx := context.Background()
	cred, session := f.signIn(t, f.alice.Name, alicePassword)
	if rec := f.reauth(t, session, alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
	}
	open := f.link(t, schema.SignInLinkPurposeSignIn, f.alice.ID)
	if rec := submitRecovery(t, f.inviteFixture, f.alice.Name, ""); rec.Code != http.StatusAccepted {
		t.Fatalf("request = %d %s", rec.Code, rec.Body)
	}
	pending := pendingRecovery(t, f.inviteFixture)
	if len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	if rec := submitRecovery(t, f.inviteFixture, f.wren.Name, ""); rec.Code != http.StatusAccepted {
		t.Fatalf("other request = %d %s", rec.Code, rec.Body)
	}
	operatorNotices, err := f.srv.store.ListAccountNotices(ctx, f.root.ID)
	if err != nil || len(operatorNotices) != 2 {
		t.Fatalf("operator notices before issue = %+v, %v", operatorNotices, err)
	}
	path := fmt.Sprintf("%s/%d/issue", recoveryQueuePath, pending[0].ID)
	var wg sync.WaitGroup
	var replies [2]*httptest.ResponseRecorder
	for i := range replies {
		wg.Go(func() { replies[i] = f.do(t, http.MethodPost, path, f.rootTok, "") })
	}
	wg.Wait()
	var issued schema.CreateSignInLinkResponseV1
	var created, missing int
	for _, rec := range replies {
		switch rec.Code {
		case http.StatusCreated:
			created++
			issued = decodeBody[schema.CreateSignInLinkResponseV1](t, rec)
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Error("link response must be no-store")
			}
		case http.StatusNotFound:
			missing++
			assertErrorBody(t, rec, http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound)
		default:
			t.Errorf("issue = %d %s", rec.Code, rec.Body)
		}
	}
	link := issued.SignInLink
	if created != 1 || missing != 1 || link.Purpose != schema.SignInLinkPurposeReset ||
		link.PrincipalID != f.alice.ID || link.CreatedBy != f.root.ID ||
		link.ExpiresAt.Time().Sub(link.CreatedAt.Time()) != 10*time.Minute {
		t.Fatalf("issue outcomes: created=%d missing=%d link=%+v", created, missing, link)
	}
	remaining, err := f.srv.store.ListAccountNotices(ctx, f.root.ID)
	if err != nil || len(remaining) != 1 || remaining[0].ID != operatorNotices[0].ID {
		t.Errorf("operator notices after issue = %+v, %v, want the newer request's notice", remaining, err)
	}
	if rec := f.reset(t, issued.Code, newAlicePassword); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "token") {
		t.Fatalf("reset = %d %s", rec.Code, rec.Body)
	}
	assertErrorBody(t, f.reset(t, issued.Code, newAlicePassword), http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid)
	assertErrorBody(t, f.redeemSignInLink(t, open.Code), http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid)
	assertErrorBody(t, f.login(t, f.alice.Name, alicePassword, ""), http.StatusUnauthorized, schema.ErrorCodeAuthFailed)
	if f.status(t, session) != http.StatusUnauthorized || f.status(t, f.aliceTok) != http.StatusUnauthorized {
		t.Error("reset left a credential standing")
	}
	if stands, err := f.srv.store.RecentAuthStands(ctx, cred, f.srv.now()); err != nil || stands {
		t.Errorf("recent auth after reset = %v, %v", stands, err)
	}
	_, signedIn := f.signIn(t, f.alice.Name, newAlicePassword)
	notices := decodeBody[schema.ListAccountNoticesResponseV1](t, f.do(t, http.MethodGet, "/v1/notices/mine", signedIn, ""))
	if len(notices.Notices) != 1 || notices.Notices[0].Kind != schema.AccountNoticeKindPasswordSetByLink || notices.Notices[0].ByName != f.root.Name {
		t.Errorf("member reset notice = %+v", notices)
	}
	for _, action := range []string{"password_reset_issued", store.AuditRecoveryRequestIssued, "password_reset"} {
		event, err := f.srv.store.LastAuditEvent(ctx, action)
		if err != nil || strings.Contains(event.Detail, issued.Code) || strings.Contains(event.Detail, store.HashSignInLinkCode(issued.Code)) {
			t.Errorf("unsafe or missing %s audit: %v", action, err)
		}
	}
}

func TestRecoveryIssueRefusesPromotedOperator(t *testing.T) {
	f := newRecoveryFixture(t)
	ctx := context.Background()
	if rec := submitRecovery(t, f.inviteFixture, f.alice.Name, ""); rec.Code != http.StatusAccepted {
		t.Fatalf("request = %d %s", rec.Code, rec.Body)
	}
	pending := pendingRecovery(t, f.inviteFixture)
	if len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	if _, err := f.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, f.alice.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%s/%d/issue", recoveryQueuePath, pending[0].ID)
	assertErrorBody(t, f.do(t, http.MethodPost, path, f.rootTok, ""), http.StatusNotFound, schema.ErrorCodeRecoveryRequestNotFound)
	if got := f.queryString(t, "SELECT COUNT(*) FROM sign_in_links WHERE purpose = 'reset'"); got != "0" {
		t.Errorf("reset links for promoted operator = %s", got)
	}
	if rows := pendingRecovery(t, f.inviteFixture); len(rows) != 1 || rows[0].ID != pending[0].ID {
		t.Errorf("pending after refusal = %+v", rows)
	}
}

func TestRecoveryInstructionsREST(t *testing.T) {
	f := newInviteFixture(t, Config{})
	text := "Contact <support>.\nOffice hours are 9–5."
	for _, tt := range []struct {
		label, token, text string
		want               int
	}{
		{"member", f.aliceTok, text, http.StatusForbidden},
		{"write", f.rootTok, text, http.StatusNoContent},
		{"too long", f.rootTok, strings.Repeat("x", schema.MaxRecoveryInstructionsBytes+1), http.StatusBadRequest},
		{"clear", f.rootTok, "", http.StatusNoContent},
	} {
		t.Run(tt.label, func(t *testing.T) {
			rec := f.do(t, http.MethodPut, recoveryHelpPath, tt.token, inviteJSON(t, schema.PutRecoveryInstructionsRequestV1{Instructions: tt.text}))
			if rec.Code != tt.want {
				t.Fatalf("set instructions = %d %s, want %d", rec.Code, rec.Body, tt.want)
			}
			if rec.Code == http.StatusNoContent {
				out := decodeBody[schema.RecoveryInstructionsV1](t, f.do(t, http.MethodGet, recoveryHelpPath, "", ""))
				if out.Instructions != tt.text || out.OperatorHelp != schema.OperatorRecoveryInstructions {
					t.Errorf("public instructions = %+v", out)
				}
			}
		})
	}
}

func TestRecoveryRequestNotifications(t *testing.T) {
	for _, tt := range []struct {
		label  string
		status int
		audit  string
	}{
		{"disabled", 0, ""},
		{"server only", 0, ""},
		{"healthy", http.StatusOK, "recovery_request_notify_sent"},
		{"unavailable", http.StatusServiceUnavailable, "recovery_request_notify_failed"},
	} {
		t.Run(tt.label, func(t *testing.T) {
			var cfg Config
			push := make(chan string, 3)
			respond := make(chan struct{})
			var release sync.Once
			if tt.status != 0 {
				ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					push <- r.URL.Path + " " + r.Header.Get("Title") + " " + string(body)
					<-respond
					w.WriteHeader(tt.status)
				}))
				t.Cleanup(ntfy.Close)
				t.Cleanup(func() { release.Do(func() { close(respond) }) })
				cfg.Ntfy = approvals.NtfyConfig{Server: ntfy.URL, ApprovalsTopic: "ops"}
			}
			if tt.label == "server only" {
				cfg.Ntfy.Server = "http://127.0.0.1:1"
			}
			f := newLoginFixture(t, cfg)
			ctx := context.Background()
			delegate, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "recovery-delegate")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, delegate.ID, store.RoleOperator, nil); err != nil {
				t.Fatal(err)
			}
			rootID, rootTok := mustCredential(t, f.authFixture, f.root.ID, nil)
			f.exec(t, "UPDATE credentials SET self_made = 1 WHERE id = ?", rootID.ID)
			if tt.status == 0 && f.srv.recoveryNtfy != nil {
				t.Fatal("configured a recovery notifier without ntfy")
			}
			var wg sync.WaitGroup
			var replies [2]*httptest.ResponseRecorder
			for i, name := range []string{f.alice.Name, strings.ToUpper(f.alice.Name)} {
				wg.Go(func() {
					replies[i] = submitRecovery(t, f.inviteFixture, name, fmt.Sprintf("192.0.2.%d:2314", i+1))
				})
			}
			wg.Wait()
			want := inviteJSON(t, schema.RequestPasswordRecoveryResponseV1{Message: schema.RecoveryRequestAcknowledgment}) + "\n"
			for _, rec := range replies {
				if rec.Code != http.StatusAccepted || rec.Body.String() != want {
					t.Fatalf("request = %d %s", rec.Code, rec.Body)
				}
			}
			if rec := submitRecovery(t, f.inviteFixture, "unknown-person", ""); rec.Code != http.StatusAccepted {
				t.Fatalf("unknown request = %d %s", rec.Code, rec.Body)
			}
			if got := f.queryString(t, "SELECT COUNT(*) FROM password_recovery_requests"); got != "1" {
				t.Errorf("total recorded requests = %s, want 1", got)
			}
			rec := f.do(t, http.MethodGet, "/v1/notices/mine", rootTok, "")
			items := decodeBody[schema.ListAccountNoticesResponseV1](t, rec).Notices
			if len(items) != 1 || items[0].Kind != schema.AccountNoticeKindRecoveryRequested || items[0].ByName != "" {
				t.Errorf("operator notices = %+v", items)
			}
			delegateNotices, err := f.srv.store.ListAccountNotices(ctx, delegate.ID)
			if err != nil || len(delegateNotices) != 1 || delegateNotices[0].Kind != schema.AccountNoticeKindRecoveryRequested {
				t.Errorf("delegate notices = %+v, %v", delegateNotices, err)
			}
			member, err := f.srv.store.ListAccountNotices(ctx, f.alice.ID)
			if err != nil || len(member) != 0 {
				t.Errorf("member notices = %+v, %v", member, err)
			}
			if tt.status == 0 {
				return
			}
			expectPush := func() {
				t.Helper()
				select {
				case payload := <-push:
					if payload != "/ops Password recovery requested Open the Conch recovery requests queue." {
						t.Errorf("ntfy payload = %q", payload)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("ntfy received no notification")
				}
			}
			expectPush()
			release.Do(func() { close(respond) })
			deadline := time.Now().Add(2 * time.Second)
			var firstPushAuditID int64
			for {
				event, err := f.srv.store.LastAuditEvent(ctx, tt.audit)
				if err == nil {
					firstPushAuditID = event.ID
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("ntfy audit = %v", err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			select {
			case payload := <-push:
				t.Errorf("extra notification: %q", payload)
			case <-time.After(100 * time.Millisecond):
			}
			if tt.label != "healthy" {
				return
			}
			pending := pendingRecovery(t, f.inviteFixture)
			if len(pending) != 1 {
				t.Fatalf("pending before dismissal = %+v", pending)
			}
			path := fmt.Sprintf("%s/%d", recoveryQueuePath, pending[0].ID)
			if rec := f.do(t, http.MethodDelete, path, f.rootTok, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("dismiss = %d %s", rec.Code, rec.Body)
			}
			for _, operatorID := range []int64{f.root.ID, delegate.ID} {
				notices, err := f.srv.store.ListAccountNotices(ctx, operatorID)
				if err != nil || len(notices) != 0 {
					t.Errorf("operator %d notices after dismissal = %+v, %v", operatorID, notices, err)
				}
			}
			if rec := submitRecovery(t, f.inviteFixture, f.alice.Name, ""); rec.Code != http.StatusAccepted || rec.Body.String() != want {
				t.Fatalf("request after dismissal = %d %s", rec.Code, rec.Body)
			}
			if rows := pendingRecovery(t, f.inviteFixture); len(rows) != 1 || rows[0].ID == pending[0].ID {
				t.Errorf("pending after resubmission = %+v, want a new request", rows)
			}
			if got := f.queryString(t, "SELECT COUNT(*) FROM password_recovery_requests"); got != "2" {
				t.Errorf("total recorded requests after resubmission = %s, want 2", got)
			}
			for _, operatorID := range []int64{f.root.ID, delegate.ID} {
				notices, err := f.srv.store.ListAccountNotices(ctx, operatorID)
				if err != nil || len(notices) != 1 || notices[0].Kind != schema.AccountNoticeKindRecoveryRequested {
					t.Errorf("operator %d notices after resubmission = %+v, %v", operatorID, notices, err)
				}
			}
			expectPush()
			waitFor(t, "resubmission's ntfy audit", func() bool {
				event, err := f.srv.store.LastAuditEvent(ctx, tt.audit)
				return err == nil && event.ID > firstPushAuditID
			})
		})
	}
}

func TestRecoveryIssueRollsBackWithRequestClosure(t *testing.T) {
	f := newRecoveryFixture(t)
	if rec := submitRecovery(t, f.inviteFixture, f.alice.Name, ""); rec.Code != http.StatusAccepted {
		t.Fatalf("request = %d %s", rec.Code, rec.Body)
	}
	pending := pendingRecovery(t, f.inviteFixture)
	if len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	f.exec(t, `CREATE TRIGGER fail_recovery_close BEFORE UPDATE ON password_recovery_requests
		BEGIN SELECT RAISE(ABORT, 'forced failure'); END`)
	path := fmt.Sprintf("%s/%d/issue", recoveryQueuePath, pending[0].ID)
	assertErrorBody(t, f.do(t, http.MethodPost, path, f.rootTok, ""), http.StatusInternalServerError, "internal_error")
	if got := f.queryString(t, "SELECT COUNT(*) FROM sign_in_links WHERE purpose = 'reset'"); got != "0" {
		t.Errorf("reset links after rollback = %s", got)
	}
	if got := f.queryString(t, "SELECT COUNT(*) FROM audit_events WHERE action = 'password_reset_issued'"); got != "0" {
		t.Errorf("link issuance audit rows after rollback = %s", got)
	}
	if rows := pendingRecovery(t, f.inviteFixture); len(rows) != 1 || rows[0].ID != pending[0].ID {
		t.Errorf("pending after rollback = %+v", rows)
	}
	f.exec(t, "DROP TRIGGER fail_recovery_close")
	if rec := f.do(t, http.MethodPost, path, f.rootTok, ""); rec.Code != http.StatusCreated {
		t.Errorf("retry = %d %s", rec.Code, rec.Body)
	}
}
