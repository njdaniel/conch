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

// TestRecentAuthClassKeptSignIns holds the rows of ADR-012's step-up
// amendment, items 1 and 2, for ordinary and kept sign-ins: on a kept
// sign-in (desktop or Android) every operator member link, limited ones
// included, needs a proof, and so does an owner's audit export; an ordinary
// operator session keeps #2830's limited link and the owner's export
// without one. A proof admits each.
func TestRecentAuthClassKeptSignIns(t *testing.T) {
	const day = 24 * time.Hour
	type request struct {
		name, method string
		path, body   func(f *operatorFixture) string
		ok           int
	}
	limited := request{"a limited member link", "POST", func(*operatorFixture) string { return "/v2/invites" },
		func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5) }, http.StatusCreated}
	unlimited := request{"an unlimited member link", "POST", func(*operatorFixture) string { return "/v2/invites" },
		func(*operatorFixture) string { return `{"kind":"member"}` }, http.StatusCreated}
	export := request{"the owner's audit export", "GET", func(*operatorFixture) string { return "/v1/audit?limit=1" },
		func(*operatorFixture) string { return "" }, http.StatusOK}
	tests := []struct {
		req request
		// session is "ordinary" (a sign-in with both factors, its own proof
		// let run out) or the client of a kept sign-in.
		session string
		proof   bool
		want    int // 0 is 403 reauth_required
	}{
		{limited, "ordinary", false, http.StatusCreated},
		{limited, schema.SignInClientDesktop, false, 0},
		{limited, schema.SignInClientAndroid, false, 0},
		{limited, schema.SignInClientDesktop, true, http.StatusCreated},
		{limited, schema.SignInClientAndroid, true, http.StatusCreated},
		{unlimited, "ordinary", false, 0},
		{unlimited, "ordinary", true, http.StatusCreated},
		{unlimited, schema.SignInClientDesktop, false, 0},
		{unlimited, schema.SignInClientDesktop, true, http.StatusCreated},
		{export, "ordinary", false, http.StatusOK},
		{export, schema.SignInClientDesktop, false, 0},
		{export, schema.SignInClientAndroid, false, 0},
		{export, schema.SignInClientDesktop, true, http.StatusOK},
		{export, schema.SignInClientAndroid, true, http.StatusOK},
	}
	for _, tt := range tests {
		name := fmt.Sprintf("%s, %s session, proof %t", tt.req.name, tt.session, tt.proof)
		t.Run(name, func(t *testing.T) {
			f := newOperatorFixture(t)
			if !isOwner(principalFromID(t, f, f.root.ID)) {
				t.Fatal("the fixture's root is not an owner")
			}
			secret := f.enrolOperator(t, f.root.ID)
			var tok string
			if tt.session == "ordinary" {
				_, tok = f.operatorSession(t, secret)
				// The sign-in's own proof (issue #1033) runs out first.
				f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
			} else {
				tok = keptSignInFrom(t, f, tt.session, f.root.Name, rootPassword, secret).Token
			}
			if tt.proof {
				f.nextStep()
				if rec := f.reauthOp(t, tok, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
					t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
				}
			}
			rec := f.send(t, tt.req.method, tt.req.path(f), tok, tt.req.body(f), "")
			if tt.want == 0 {
				assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeReauthRequired)
				return
			}
			if rec.Code != tt.want {
				t.Errorf("status = %d %s, want %d", rec.Code, rec.Body, tt.want)
			}
		})
	}
}

// principalFromID is the server's view of principal id.
func principalFromID(t *testing.T, f *operatorFixture, id int64) store.Principal {
	t.Helper()
	p, err := f.srv.store.PrincipalByID(context.Background(), id)
	if err != nil {
		t.Fatalf("principal %d: %v", id, err)
	}
	return p
}

// queryInt reads one integer from the fixture's database file, underneath
// the store, as exec writes there.
func (f *loginFixture) queryInt(t *testing.T, query string, args ...any) int64 {
	t.Helper()
	path, ok := testDBPaths.Load(f.srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int64
	if err := db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestRecentAuthGateSlides pins the gate's side of the slide (step-up
// amendment, item 3) on a kept sign-in's proof: a request the proof admits
// moves its end to ten minutes after it only when it is a write that
// answers 2xx, up to 30 minutes after the proof was made; a refused
// request, whoami, a route outside the class and a read in the class (the
// owner's audit export) move nothing, and a proof with no start time never
// slides.
func TestRecentAuthGateSlides(t *testing.T) {
	const m = time.Minute
	type step struct {
		at   time.Duration // after the proof
		what string        // "sensitive", "refused", "whoami", "read", "export"
		want int
	}
	tests := []struct {
		name    string
		legacy  bool // the proof has no start time, as one from before the slide
		steps   []step
		wantEnd time.Duration // after the proof
	}{
		{"a 2xx slides", false, []step{{5 * m, "sensitive", http.StatusCreated}}, 15 * m},
		{"a refused request does not slide", false, []step{{5 * m, "refused", http.StatusBadRequest}}, 10 * m},
		{"whoami does not slide", false, []step{{5 * m, "whoami", http.StatusOK}}, 10 * m},
		{"a read outside the class does not slide", false, []step{{5 * m, "read", http.StatusOK}}, 10 * m},
		// The kept sign-in is the owner's: its export needs the proof
		// (item 2), and answers 200 on it, but a read never slides.
		{"a read in the class, the owner's audit export, does not slide", false, []step{{5 * m, "export", http.StatusOK}}, 10 * m},
		{"a write after an export still slides", false, []step{{3 * m, "export", http.StatusOK}, {5 * m, "sensitive", http.StatusCreated}}, 15 * m},
		{"uses in a row extend it", false, []step{{9 * m, "sensitive", http.StatusCreated}, {18 * m, "sensitive", http.StatusCreated}}, 28 * m},
		{"at the cap it ends 30 minutes after the proof", false, []step{
			{9 * m, "sensitive", http.StatusCreated}, {18 * m, "sensitive", http.StatusCreated}, {27 * m, "sensitive", http.StatusCreated},
			{30 * m, "sensitive", http.StatusForbidden},
		}, 30 * m},
		{"a proof with no start time never slides", true, []step{
			{5 * m, "sensitive", http.StatusCreated}, {10 * m, "sensitive", http.StatusForbidden},
		}, 10 * m},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newOperatorFixture(t)
			secret := f.enrolOperator(t, f.root.ID)
			kept := keptSignIn(t, f, secret)
			if rec := f.reauthOp(t, kept.Token, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
				t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
			}
			proved := f.srv.now()
			if tt.legacy {
				f.exec(t, "UPDATE credentials SET recent_auth_since = NULL WHERE id = ?", kept.Credential.ID)
			}
			for _, s := range tt.steps {
				f.advance(proved.Add(s.at).Sub(f.srv.now()))
				var rec *httptest.ResponseRecorder
				switch s.what {
				case "sensitive":
					rec = f.sensitive(t, kept.Token)
				case "refused":
					rec = f.send(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", f.alice.ID), kept.Token, `{`, "")
				case "whoami":
					rec = f.send(t, "GET", "/v1/whoami", kept.Token, "", "")
				case "read":
					rec = f.send(t, "GET", "/v1/channels", kept.Token, "", "")
				case "export":
					rec = f.send(t, "GET", "/v1/audit?limit=1", kept.Token, "", "")
				}
				if rec.Code != s.want {
					t.Fatalf("%s at +%v = %d %s, want %d", s.what, s.at, rec.Code, rec.Body, s.want)
				}
			}
			end := f.queryInt(t, "SELECT recent_auth_until FROM credentials WHERE id = ?", kept.Credential.ID)
			if want := proved.Add(tt.wantEnd).Truncate(time.Millisecond); end != want.UnixMilli() {
				t.Errorf("the proof ends at +%v, want +%v", time.UnixMilli(end).Sub(proved), tt.wantEnd)
			}
		})
	}
}

// TestKeptDecisionAcrossTheSlide is the approval path end to end (CLAUDE.md
// rule 3) for the sliding proof: an agent requests a gated action, the
// request is notified, the operator decides from a kept sign-in, the
// resolution is notified, the action runs, and the audit chain says so,
// with the proof's start time on the decision. A decision across a slide
// is accepted; one past the 30-minute cap, after a password change, or
// racing a password change is refused, leaves the approval pending and
// unnotified, and the approval resolves only by a later, valid decision.
// The race of a clear against a slide itself is the store's
// TestRecentAuthClearRacingASlide.
func TestKeptDecisionAcrossTheSlide(t *testing.T) {
	const m = time.Minute
	tests := []struct {
		name string
		// before runs after the request and the proof, and returns the
		// token the first decision is tried with.
		before func(t *testing.T, c *keptChain) (tryWith string)
		// wantStatus and wantCode are the first decision's refusal; a zero
		// wantStatus accepts it.
		wantStatus int
		wantCode   string
		// after prepares the decision that resolves a refused approval and
		// returns its token and the start of the proof it decides under
		// (zero for a session that is not kept).
		after func(c *keptChain, t *testing.T) (string, time.Time)
	}{
		{name: "a decision across a slide is accepted", before: func(t *testing.T, c *keptChain) string {
			c.at(t, 8*m)
			if rec := c.f.sensitive(t, c.kept); rec.Code != http.StatusCreated {
				t.Fatalf("a use at +8m = %d %s", rec.Code, rec.Body)
			}
			// Past the proof's first ten minutes, within the slide.
			c.at(t, 15*m)
			return c.kept
		}},
		{name: "a decision past the 30-minute cap is refused", before: func(t *testing.T, c *keptChain) string {
			for _, at := range []time.Duration{9 * m, 18 * m, 27 * m} {
				c.at(t, at)
				if rec := c.f.sensitive(t, c.kept); rec.Code != http.StatusCreated {
					t.Fatalf("a use at +%v = %d %s", at, rec.Code, rec.Body)
				}
			}
			c.at(t, 30*m)
			return c.kept
		}, wantStatus: http.StatusForbidden, wantCode: schema.ErrorCodeReauthRequired, after: (*keptChain).reproveKept},
		{name: "a decision after a password change is refused", before: func(t *testing.T, c *keptChain) string {
			c.at(t, 2*m)
			c.changePassword(t)
			return c.kept
		}, wantStatus: http.StatusUnauthorized, wantCode: "unauthenticated", after: (*keptChain).decideWithWindow},
		{name: "a password change between authentication and the decision refuses it", before: func(t *testing.T, c *keptChain) string {
			c.at(t, 2*m)
			// The change lands after the request authenticated and before
			// the deciding transaction reads the proof. It revokes the kept
			// sign-in, so the transaction's re-read finds no standing proof
			// (the credential is dead) and refuses reauth_required: this
			// pins the re-check in the deciding transaction, not the clear
			// winning a slide.
			c.f.srv.beforeDecide = func() {
				c.f.srv.beforeDecide = nil
				c.changePassword(t)
			}
			return c.kept
		}, wantStatus: http.StatusForbidden, wantCode: schema.ErrorCodeReauthRequired, after: (*keptChain).decideWithWindow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newKeptChain(t)
			tok := tt.before(t, c)
			rec := c.decide(t, tok)
			proofStart := c.proved
			if tt.wantStatus != 0 {
				assertErrorBody(t, rec, tt.wantStatus, tt.wantCode)
				a, err := c.f.srv.store.ApprovalByID(context.Background(), c.id)
				if err != nil || a.State != schema.ApprovalStatePending || c.ntfy.count() != 1 || c.d.aliceDisabled(t) {
					t.Fatalf("after the refused decision: state=%s err=%v notifications=%d disabled=%t",
						a.State, err, c.ntfy.count(), c.d.aliceDisabled(t))
				}
				tok, proofStart = tt.after(c, t)
				rec = c.decide(t, tok)
			}
			if rec.Code != http.StatusOK || decodeBody[schema.CastDecisionResponseV1](t, rec).State != schema.ApprovalStateResolved {
				t.Fatalf("the deciding decision = %d %s", rec.Code, rec.Body)
			}
			c.ntfy.waitFor(t, 2)
			c.runAndCheckChain(t, proofStart)
		})
	}
}

// keptChain is an approval waiting on an operator who holds a kept sign-in
// with a proof made at proved, and an ordinary session beside it.
type keptChain struct {
	f      *operatorFixture
	d      *doorFixture
	ntfy   *ntfyRecorder
	secret []byte
	kept   string
	window string
	proved time.Time
	id     int64
}

func newKeptChain(t *testing.T) *keptChain {
	t.Helper()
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
	c := &keptChain{f: f, d: d, ntfy: ntfy, secret: f.enrolOperator(t, f.root.ID)}
	_, c.window = f.operatorSession(t, c.secret)
	f.nextStep()
	c.kept = keptSignIn(t, f, c.secret).Token
	// Request, then notify: the first notification is the request's.
	c.id = d.submitGated(t, submitBody(schema.AdminActionDisableMember, principalTarget(f.alice.ID), "", "alice asked to leave"))
	ntfy.waitFor(t, 1)
	// A kept sign-in decides nothing without a proof (decision B).
	assertErrorBody(t, c.decide(t, c.kept), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	c.reproveKept(t)
	return c
}

// at moves the clock to d after the proof.
func (c *keptChain) at(t *testing.T, d time.Duration) {
	t.Helper()
	c.f.advance(c.proved.Add(d).Sub(c.f.srv.now()))
}

func (c *keptChain) decide(t *testing.T, tok string) *httptest.ResponseRecorder {
	t.Helper()
	body := inviteJSON(t, schema.CastDecisionRequestV1{OptionID: "run", Reason: "approved"})
	return c.f.send(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", c.id), tok, body, "")
}

// reproveKept gives the kept sign-in a fresh proof and returns it with the
// proof's start.
func (c *keptChain) reproveKept(t *testing.T) (string, time.Time) {
	t.Helper()
	c.f.nextStep()
	if rec := c.f.reauthOp(t, c.kept, rootPassword, c.f.code(c.secret)); rec.Code != http.StatusOK {
		t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
	}
	c.proved = c.f.srv.now().Truncate(time.Millisecond)
	return c.kept, c.proved
}

// changePassword changes the operator's password from the ordinary session,
// which is rotated and kept as c.window: every other credential, the kept
// sign-in included, ends, and with them every proof.
func (c *keptChain) changePassword(t *testing.T) {
	t.Helper()
	c.f.nextStep()
	rec := c.f.send(t, "PUT", "/v1/password/mine", c.window, inviteJSON(t, schema.ChangePasswordRequestV1{
		Current: rootPassword, Password: "a separate passphrase for this test", Code: c.f.code(c.secret),
	}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("password change = %d %s", rec.Code, rec.Body)
	}
	c.window = decodeBody[schema.PasswordUpdatedResponseV1](t, rec).Token
	if auth := c.f.whoamiAuth(t, c.window); auth == nil || auth.RecentAuthUntil != nil {
		t.Fatalf("the rotated session holds a proof: %+v", auth)
	}
}

// decideWithWindow decides with the ordinary session, which needs no proof.
func (c *keptChain) decideWithWindow(*testing.T) (string, time.Time) { return c.window, time.Time{} }

// runAndCheckChain runs the approved action and checks the audit chain:
// request, notify, decision, resolution, notify, action. The decision names
// the proof's start when it came from the kept sign-in.
func (c *keptChain) runAndCheckChain(t *testing.T, proofStart time.Time) {
	t.Helper()
	rec := c.d.run(t, c.id, c.d.agentTok)
	if rec.Code != http.StatusOK {
		t.Fatalf("run = %d %s", rec.Code, rec.Body)
	}
	res := decodeBody[schema.AdminActionResultV1](t, rec)
	if res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusOK || !c.d.aliceDisabled(t) {
		t.Fatalf("run result = %+v, alice disabled=%t", res, c.d.aliceDisabled(t))
	}
	agent := fmt.Sprintf("principal:%d", c.d.agent.ID)
	operator := fmt.Sprintf("principal:%d", c.f.root.ID)
	subject := fmt.Sprintf("approval:%d", c.id)
	target := fmt.Sprintf("principal:%d", c.f.alice.ID)
	var chain, decisions []string
	for _, e := range c.f.audit(t) {
		if e.Subject == subject || (e.Subject == target && e.Action == "principal_disabled") {
			chain = append(chain, e.Action+" "+e.Actor)
		}
		if e.Subject == subject && e.Action == store.AuditDecisionCast {
			decisions = append(decisions, e.Detail)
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
	wantDetail := `option=run reason="approved"`
	if !proofStart.IsZero() {
		wantDetail += " proof_since=" + proofStart.UTC().Format(time.RFC3339Nano)
	}
	if len(decisions) != 1 || decisions[0] != wantDetail {
		t.Errorf("decision_cast details = %q, want [%q]", decisions, wantDetail)
	}
	if strings.Contains(strings.Join(decisions, " "), c.kept) {
		t.Error("a decision's audit names the bearer")
	}
}
