package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// keptDecisionFixture is an operator fixture where root, an enrolled
// operator, decides in blue; alice, a member without the decide right,
// requests ordinary approvals there and the agent requests gated ones (disable_member, manage_members).
type keptDecisionFixture struct {
	*operatorFixture
	door   *doorFixture
	secret []byte
}

func newKeptDecisionFixture(t *testing.T, cfg Config) *keptDecisionFixture {
	t.Helper()
	ctx := context.Background()
	cfg.TOTPKey = testTOTPKey(t)
	f := &operatorFixture{newLoginFixture(t, cfg)}
	d := &doorFixture{authFixture: f.authFixture, approvalCh: f.blue, agent: f.bot, agentTok: f.botTok}
	yes := true
	if _, err := f.srv.store.PutChannelMember(ctx, "system", f.blue.ID, f.root.ID, 0, &yes); err != nil {
		t.Fatal(err)
	}
	// alice requests; she does not decide (a decider in an AI
	// administrator's approval channel must hold its permissions).
	no := false
	if _, err := f.srv.store.PutChannelMember(ctx, "system", f.blue.ID, f.alice.ID, 0, &no); err != nil {
		t.Fatal(err)
	}
	d.grant(t, d.agent.ID, schema.PermManageMembers)
	return &keptDecisionFixture{operatorFixture: f, door: d, secret: f.enrolOperator(t, f.root.ID)}
}

// ordinary raises an approval alice requests in blue; it gates nothing.
func (k *keptDecisionFixture) ordinary(t *testing.T) int64 {
	t.Helper()
	rec := k.send(t, "POST", "/v1/approvals", k.aliceTok, createApprovalBody(k.blue.ID, 0), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create approval = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.CreateApprovalResponseV1](t, rec).Approval.ID
}

// gated raises an approval the agent requests through the admin door.
func (k *keptDecisionFixture) gated(t *testing.T) int64 {
	t.Helper()
	return k.door.submitGated(t, submitBody(schema.AdminActionDisableMember, principalTarget(k.alice.ID), "", "alice asked to leave"))
}

func (k *keptDecisionFixture) decide(t *testing.T, id int64, token, option string) *httptest.ResponseRecorder {
	t.Helper()
	body := inviteJSON(t, schema.CastDecisionRequestV1{OptionID: option, Reason: "decided"})
	return k.send(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", id), token, body, "")
}

func (k *keptDecisionFixture) reauth(t *testing.T, token string) {
	t.Helper()
	if rec := k.reauthOp(t, token, rootPassword, k.code(k.secret)); rec.Code != http.StatusOK {
		t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
	}
	k.nextStep()
}

// reauthDenials counts the recent-auth refusals of the decision route
// audited against actor.
func (k *keptDecisionFixture) reauthDenials(t *testing.T, actor int64) int {
	t.Helper()
	n := 0
	for _, e := range k.audit(t) {
		if e.Action == "access_denied" && e.Actor == fmt.Sprintf("principal:%d", actor) &&
			e.Subject == "POST /v1/approvals/{id}/decisions" && e.Detail == schema.ErrorCodeReauthRequired {
			n++
		}
	}
	return n
}

// TestKeptSignInDecisionNeedsRecentAuthOverHTTP is ADR-012's phone
// amendment, decision B (issue #2855), on the one route that decides
// approvals (POST /v1/approvals/{id}/decisions; the CLI, the TUI, the web
// and desktop clients all decide through it, and no MCP tool or socket
// message decides): a kept sign-in decides any approval only with a standing
// recent-auth proof, and every other credential decides as before.
func TestKeptSignInDecisionNeedsRecentAuthOverHTTP(t *testing.T) {
	type credential func(t *testing.T, k *keptDecisionFixture) (token string, decider int64)
	kept := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		return keptSignInAs(t, k.operatorFixture, k.root.Name, rootPassword, k.secret).Token, k.root.ID
	}
	// The phone's kept sign-in (ADR-012 phone amendment, item 2): the same
	// rule as the desktop's.
	androidKept := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		return keptSignInFrom(t, k.operatorFixture, schema.SignInClientAndroid, k.root.Name, rootPassword, k.secret).Token, k.root.ID
	}
	androidReauthed := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		tok, id := androidKept(t, k)
		k.reauth(t, tok)
		return tok, id
	}
	androidLapsed := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		tok, id := androidReauthed(t, k)
		k.advance(schema.RecentAuthLifetimeSeconds * time.Second)
		return tok, id
	}
	keptReauthed := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		tok, id := kept(t, k)
		k.reauth(t, tok)
		return tok, id
	}
	keptLapsed := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		tok, id := keptReauthed(t, k)
		k.advance(schema.RecentAuthLifetimeSeconds * time.Second)
		return tok, id
	}
	session := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		_, tok := k.operatorSession(t, k.secret)
		return tok, k.root.ID
	}
	sessionLapsed := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		tok, id := session(t, k)
		k.advance(schema.RecentAuthLifetimeSeconds * time.Second)
		return tok, id
	}
	script := func(t *testing.T, k *keptDecisionFixture) (string, int64) {
		_, tok := mustCredential(t, k.authFixture, k.root.ID, nil)
		return tok, k.root.ID
	}
	agent := func(_ *testing.T, k *keptDecisionFixture) (string, int64) { return k.botTok, k.bot.ID }

	for _, tt := range []struct {
		name       string
		cred       credential
		gated      bool
		wantStatus int
		wantCode   string
	}{
		{"kept sign-in without a proof, ordinary approval", kept, false, http.StatusForbidden, schema.ErrorCodeReauthRequired},
		{"kept sign-in without a proof, admin approval", kept, true, http.StatusForbidden, schema.ErrorCodeReauthRequired},
		{"kept sign-in with a lapsed proof, ordinary approval", keptLapsed, false, http.StatusForbidden, schema.ErrorCodeReauthRequired},
		{"kept sign-in with a lapsed proof, admin approval", keptLapsed, true, http.StatusForbidden, schema.ErrorCodeReauthRequired},
		{"kept sign-in with a proof, ordinary approval", keptReauthed, false, http.StatusOK, ""},
		{"kept sign-in with a proof, admin approval", keptReauthed, true, http.StatusOK, ""},
		{"android kept sign-in without a proof, ordinary approval", androidKept, false, http.StatusForbidden, schema.ErrorCodeReauthRequired},
		{"android kept sign-in without a proof, admin approval", androidKept, true, http.StatusForbidden, schema.ErrorCodeReauthRequired},
		{"android kept sign-in with a lapsed proof, ordinary approval", androidLapsed, false, http.StatusForbidden, schema.ErrorCodeReauthRequired},
		{"android kept sign-in with a proof, ordinary approval", androidReauthed, false, http.StatusOK, ""},
		{"android kept sign-in with a proof, admin approval", androidReauthed, true, http.StatusOK, ""},
		{"operator session with its sign-in proof, ordinary approval", session, false, http.StatusOK, ""},
		{"operator session with its sign-in proof, admin approval", session, true, http.StatusOK, ""},
		{"operator session past its proof, ordinary approval", sessionLapsed, false, http.StatusOK, ""},
		{"operator session past its proof, admin approval", sessionLapsed, true, http.StatusOK, ""},
		{"script credential, ordinary approval", script, false, http.StatusOK, ""},
		{"script credential, admin approval", script, true, http.StatusOK, ""},
		// Agents never decide: the humans-only gate answers before the store.
		{"agent credential, ordinary approval", agent, false, http.StatusForbidden, "forbidden"},
		{"agent credential, admin approval", agent, true, http.StatusForbidden, "forbidden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			k := newKeptDecisionFixture(t, Config{})
			id, option := k.ordinary(t), "approve"
			if tt.gated {
				id, option = k.gated(t), "run"
			}
			tok, decider := tt.cred(t, k)
			before := k.reauthDenials(t, decider)
			rec := k.decide(t, id, tok, option)
			a, err := k.srv.store.ApprovalByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantStatus != http.StatusOK {
				assertErrorBody(t, rec, tt.wantStatus, tt.wantCode)
				if a.State != schema.ApprovalStatePending {
					t.Errorf("state after refusal = %s, want pending", a.State)
				}
				wantDenials := 0
				if tt.wantCode == schema.ErrorCodeReauthRequired {
					wantDenials = 1
				}
				if got := k.reauthDenials(t, decider) - before; got != wantDenials {
					t.Errorf("recent-auth refusals audited = %d, want %d", got, wantDenials)
				}
				return
			}
			if rec.Code != http.StatusOK || decodeBody[schema.CastDecisionResponseV1](t, rec).State != schema.ApprovalStateResolved {
				t.Fatalf("decision = %d %s, want resolved", rec.Code, rec.Body)
			}
			if a.State != schema.ApprovalStateResolved {
				t.Errorf("state = %s, want resolved", a.State)
			}
		})
	}
}

// TestKeptOperatorOrdinaryDecisionFullChain is the rule 3 chain for issue
// #2855: request -> notify -> refusal -> re-auth -> resolve -> audit, for an
// ordinary approval (one that gates nothing) decided on a kept sign-in.
// TestKeptOperatorDecisionFullChain is the same chain for an admin approval.
func TestKeptOperatorOrdinaryDecisionFullChain(t *testing.T) {
	ctx := context.Background()
	ntfy := newNtfyRecorder(t)
	k := newKeptDecisionFixture(t, Config{Ntfy: approvals.NtfyConfig{
		Server: ntfy.srv.URL, ApprovalsTopic: "approvals", UrgentTopic: "urgent", Timeout: time.Second,
	}})
	keptTok := keptSignIn(t, k.operatorFixture, k.secret).Token

	// Request and notify.
	id := k.ordinary(t)
	ntfy.waitFor(t, 1)

	// The kept sign-in alone is refused, and the refusal is audited.
	assertErrorBody(t, k.decide(t, id, keptTok, "approve"), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	if got := k.reauthDenials(t, k.root.ID); got != 1 {
		t.Fatalf("recent-auth refusals audited = %d, want 1", got)
	}
	// A proof that lapses between authentication and the deciding
	// transaction is refused there too.
	k.reauth(t, keptTok)
	k.srv.beforeDecide = func() { k.advance(schema.RecentAuthLifetimeSeconds * time.Second) }
	assertErrorBody(t, k.decide(t, id, keptTok, "approve"), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	k.srv.beforeDecide = nil
	if a, err := k.srv.store.ApprovalByID(ctx, id); err != nil || a.State != schema.ApprovalStatePending || ntfy.count() != 1 {
		t.Fatalf("after refused decisions: state=%s err=%v notifications=%d", a.State, err, ntfy.count())
	}

	// Re-authenticate with password and code, then decide.
	k.reauth(t, keptTok)
	rec := k.decide(t, id, keptTok, "approve")
	if rec.Code != http.StatusOK || decodeBody[schema.CastDecisionResponseV1](t, rec).State != schema.ApprovalStateResolved {
		t.Fatalf("decision with a fresh proof = %d %s", rec.Code, rec.Body)
	}
	ntfy.waitFor(t, 2)

	// Audit: the chain on the approval, unchanged by the refusals, which
	// are recorded as access denials on the route.
	alice := fmt.Sprintf("principal:%d", k.alice.ID)
	operator := fmt.Sprintf("principal:%d", k.root.ID)
	subject := fmt.Sprintf("approval:%d", id)
	var chain []string
	for _, e := range k.audit(t) {
		if e.Subject == subject {
			chain = append(chain, e.Action+" "+e.Actor)
		}
	}
	want := []string{
		store.AuditApprovalCreated + " " + alice,
		approvals.AuditNotifySent + " system",
		store.AuditDecisionCast + " " + operator,
		store.AuditApprovalResolved + " system",
		approvals.AuditNotifySent + " system",
	}
	if !slices.Equal(chain, want) {
		t.Errorf("audit chain = %q, want %q", chain, want)
	}
	if got := k.reauthDenials(t, k.root.ID); got < 1 {
		t.Errorf("recent-auth refusals audited = %d, want at least 1", got)
	}
}

// TestDecisionWithACredentialNoLongerTheDecidersIsUnauthenticated pins the
// answer when the deciding credential stops being the decider's between
// authentication and the deciding transaction: 401, nothing decided.
func TestDecisionWithACredentialNoLongerTheDecidersIsUnauthenticated(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t)
	now := time.Now()
	a, err := d.srv.store.CreateApproval(ctx, store.ApprovalParams{
		RequesterID: d.agent.ID, ChannelID: d.approvalCh.ID, Title: "deploy", Body: "ship it",
		Options:  []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}},
		Deadline: now.Add(time.Hour), GraceDeadline: now.Add(2 * time.Hour), Quorum: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.srv.beforeDecide = func() {
		if _, err := d.db.ExecContext(ctx, "UPDATE credentials SET principal_id = ? WHERE principal_id = ?", d.alice.ID, d.root.ID); err != nil {
			t.Error(err)
		}
	}
	rec := d.do(t, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", a.ID), d.rootTok, `{"option_id":"yes","reason":"ok"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("decision = %d %s, want 401", rec.Code, rec.Body)
	}
	if after, err := d.srv.store.ApprovalByID(ctx, a.ID); err != nil || after.State != schema.ApprovalStatePending {
		t.Fatalf("after refusal: state %s, %v; want pending", after.State, err)
	}
}
