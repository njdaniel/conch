package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestInvitesEndOverREST: each route that ends a person's standing, or what
// they issued, closes the invites they made and those somebody made with a
// credential of theirs (issue #3556), at v1 and v2, with one audit row each by
// whoever called. quinn is the person. rita uses a credential quinn made for
// her beside a session of her own, and sam one rita made with quinn's, so two
// people stand behind his. What rita made in her own session, and what sam made
// with a credential of the owner's, stays. So does, on a demotion only, the
// link quinn made himself and could make again as a member (issue #1165).
func TestInvitesEndOverREST(t *testing.T) {
	for _, tt := range []struct {
		name, method, path, body, reason string
		// answer, when set, is the whole answer: it says nothing of the
		// invites, which have no place in it.
		answer string
	}{
		{"disable", "POST", "/v1/principals/QUINN/disable", "", store.InviteCloseCreatorDisabled, ""},
		{"disable everyone wren invited", "POST", "/v1/principals/WREN/disable-invitees", `{"dry_run":false}`, store.InviteCloseCreatorDisabled, ""},
		{"disable everyone who joined with wren's invite", "POST", "/v1/invites/INVITE/disable-joiners", `{"dry_run":false}`, store.InviteCloseCreatorDisabled, ""},
		{"hide", "POST", "/v1/principals/QUINN/hide", "", store.InviteCloseCreatorDisabled, ""},
		{"demotion", "PUT", "/v1/principals/QUINN/role", `{"role":"member"}`, store.InviteClosePermissionRevoked, ""},
		{"revoke-all", "POST", "/v1/principals/QUINN/issued/revoke-all", "", store.InviteCloseIssuedRevoked, `{"credentials_revoked":2,"hooks_revoked":0}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			ctx := context.Background()
			st := f.srv.store
			root := fmt.Sprintf("principal:%d", f.root.ID)
			setRole := func(id int64, r store.Role) {
				t.Helper()
				if _, err := st.SetRole(ctx, root, f.root.ID, id, r, nil); err != nil {
					t.Fatal(err)
				}
			}
			// quinn joined through an invite of wren's. The bulk disables leave
			// operators alone, so for them quinn is one no longer.
			setRole(f.wren.ID, store.RoleOperator)
			_, wrenTok := mustCredential(t, f.authFixture, f.wren.ID, nil)
			wrens := f.createMemberLink(t, wrenTok, schema.CreateInviteRequestV2{Kind: schema.InviteKindMember})
			rec := f.redeemWithPassword(t, wrens.Code, "quinn")
			if rec.Code != http.StatusCreated {
				t.Fatalf("join = %d %s", rec.Code, rec.Body)
			}
			quinn := decodeBody[schema.RedeemInviteResponseV1](t, rec).Principal.ID
			setRole(quinn, store.RoleOperator)
			_, quinnTok := mustCredential(t, f.authFixture, quinn, nil)
			operator := func(name string) (int64, string) {
				t.Helper()
				p, err := st.CreatePrincipal(ctx, store.PrincipalHuman, name)
				if err != nil {
					t.Fatal(err)
				}
				setRole(p.ID, store.RoleOperator)
				_, tok := mustCredential(t, f.authFixture, p.ID, nil)
				return p.ID, tok
			}
			credential := func(tok string, id int64) string {
				t.Helper()
				rec := f.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", id), tok, `{"label":"for them"}`)
				if rec.Code != http.StatusCreated {
					t.Fatalf("issue = %d %s", rec.Code, rec.Body)
				}
				return decodeBody[schema.CreateCredentialResponseV1](t, rec).Token
			}
			rita, ritaTok := operator("rita")
			sam, _ := operator("sam")
			forRita := credential(quinnTok, rita)
			forSam := credential(forRita, sam)
			invite := func(tok string, never bool) schema.CreateInviteResponseV2 {
				t.Helper()
				req := schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, NeverExpires: never}
				if never {
					req.LandingChannels = []string{"general"}
				}
				return f.createMemberLink(t, tok, req)
			}
			own := invite(quinnTok, false)
			gone := []schema.CreateInviteResponseV2{invite(quinnTok, true),
				invite(forRita, false), invite(forRita, true), invite(forSam, false), invite(forSam, true)}
			stay := []schema.CreateInviteResponseV2{invite(ritaTok, true), invite(credential(f.rootTok, sam), true), invite(f.rootTok, false)}
			if tt.name == "demotion" {
				stay = append(stay, own)
			} else {
				gone = append([]schema.CreateInviteResponseV2{own}, gone...)
			}

			if strings.Contains(tt.name, "everyone") {
				// Without the demotion's own closing, which has its case.
				f.exec(t, "UPDATE principals SET role = 'member' WHERE id = ?", quinn)
			}
			before := len(auditRows(t, f.authFixture, store.AuditInviteClosed))
			path := strings.NewReplacer("QUINN", fmt.Sprint(quinn), "WREN", fmt.Sprint(f.wren.ID), "INVITE", fmt.Sprint(wrens.Invite.ID)).Replace(tt.path)
			rec = f.do(t, tt.method, path, f.rootTok, tt.body)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
				t.Fatalf("%s %s = %d %s", tt.method, path, rec.Code, rec.Body)
			}
			if got := strings.TrimSpace(rec.Body.String()); tt.answer != "" && got != tt.answer {
				t.Errorf("answer = %s, want %s", got, tt.answer)
			}

			for i, l := range gone {
				body := inviteJSON(t, schema.InvitePreviewRequestV1{Code: l.Code})
				assertErrorBody(t, f.previewV2(t, l.Code), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
				assertErrorBody(t, f.send(t, "POST", "/v1/invites/preview", "", body, ""), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
				assertErrorBody(t, f.redeemWithPassword(t, l.Code, fmt.Sprintf("late-%d", i)), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
			}
			for i, l := range stay {
				if rec := f.redeemWithPassword(t, l.Code, fmt.Sprintf("welcome-%d", i)); rec.Code != http.StatusCreated {
					t.Errorf("redeem somebody else's invite %d = %d %s, want 201", l.Invite.ID, rec.Code, rec.Body)
				}
			}

			var got, want []string
			for _, e := range auditRows(t, f.authFixture, store.AuditInviteClosed)[before:] {
				_, reason, _ := strings.Cut(e.Detail, " reason=")
				if e.Subject != fmt.Sprintf("invite:%d", wrens.Invite.ID) {
					got = append(got, e.Actor+" "+e.Subject+" "+reason)
				}
			}
			for _, l := range gone {
				want = append(want, fmt.Sprintf("%s invite:%d %s", root, l.Invite.ID, tt.reason))
			}
			if !slices.Equal(got, want) {
				t.Errorf("invite_closed rows = %q, want %q", got, want)
			}
		})
	}
}

// TestClaimedLinkEndsWithEveryoneBehindIt is the rule 3 chain for what a
// claimed link records (issue #3556): request, notify, resolve, claim, audit,
// and then the end of somebody behind the claimer's credential. quinn works
// with a credential the owner made for him and issued bea's with it, so two
// people stand behind the link she claims. It works until quinn is disabled,
// demoted or has what he issued ended. The link carl claimed in a session of
// his own, by the same approver, works throughout.
func TestClaimedLinkEndsWithEveryoneBehindIt(t *testing.T) {
	for _, tt := range []struct{ name, method, path, body, reason string }{
		{"disable", "POST", "/v1/principals/%d/disable", "", store.InviteCloseCreatorDisabled},
		{"demotion", "PUT", "/v1/principals/%d/role", `{"role":"member"}`, store.InviteClosePermissionRevoked},
		{"revoke-all", "POST", "/v1/principals/%d/issued/revoke-all", "", store.InviteCloseIssuedRevoked},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			l := newLinkFixture(t)
			root := fmt.Sprintf("principal:%d", l.root.ID)
			credential := func(tok string, id int64) string {
				t.Helper()
				rec := l.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", id), tok, `{"label":"for them"}`)
				if rec.Code != http.StatusCreated {
					t.Fatalf("issue = %d %s", rec.Code, rec.Body)
				}
				return decodeBody[schema.CreateCredentialResponseV1](t, rec).Token
			}
			quinn, err := l.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "quinn")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := l.srv.store.SetRole(ctx, root, l.root.ID, quinn.ID, store.RoleOperator, nil); err != nil {
				t.Fatal(err)
			}
			carl, err := l.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "carl")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := l.srv.store.SetMayInvite(ctx, root, carl.ID, true); err != nil {
				t.Fatal(err)
			}
			_, carlTok := mustCredential(t, l.authFixture, carl.ID, nil)
			beaTok := credential(credential(l.rootTok, quinn.ID), l.bea.ID)

			// Request, notify, resolve, claim, for bea and then for carl.
			var links []schema.ClaimMemberLinkRequestResponseV1
			var approvals []int64
			for i, tok := range []string{beaTok, carlTok} {
				rec := l.request(t, tok, `{"note":"for my brother"}`)
				if rec.Code != http.StatusCreated {
					t.Fatalf("request = %d %s", rec.Code, rec.Body)
				}
				req := decodeBody[schema.MemberLinkRequestV1](t, rec)
				approvals = append(approvals, req.ApprovalID)
				name := []string{`"bea"`, `"carl"`}[i]
				if p := l.waitPushes(t, 2*i+1, "the request"); !slices.ContainsFunc(p, func(s string) bool { return strings.Contains(s, name) }) {
					t.Errorf("notifications = %q, want one naming %s", p, name)
				}
				if rec := l.decide(t, l.ritaTok, req.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
					t.Fatalf("rita's approval = %d %s", rec.Code, rec.Body)
				}
				l.waitPushes(t, 2*i+2, "the approval")
				if rec = l.claim(t, tok, req.ID); rec.Code != http.StatusOK {
					t.Fatalf("claim = %d %s", rec.Code, rec.Body)
				}
				links = append(links, decodeBody[schema.ClaimMemberLinkRequestResponseV1](t, rec))
			}
			beas, carls := links[0], links[1]
			var issuer int64
			if err := l.db.QueryRow("SELECT credential_issuer FROM invites WHERE id = ?", beas.Invite.ID).Scan(&issuer); err != nil || issuer != 0 {
				t.Fatalf("credential_issuer = %d, %v; want 0, for two people", issuer, err)
			}
			for _, c := range links {
				if rec := l.preview(t, c.Code); rec.Code != http.StatusOK {
					t.Fatalf("preview before = %d %s", rec.Code, rec.Body)
				}
			}

			if rec := l.do(t, tt.method, fmt.Sprintf(tt.path, quinn.ID), l.rootTok, tt.body); rec.Code != http.StatusOK {
				t.Fatalf("%s = %d %s", tt.name, rec.Code, rec.Body)
			}
			assertErrorBody(t, l.preview(t, beas.Code), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
			assertErrorBody(t, l.redeem(t, beas.Code, "late"), http.StatusNotFound, schema.ErrorCodeInviteInvalid)
			if rec := l.redeem(t, carls.Code, "welcome"); rec.Code != http.StatusCreated {
				t.Errorf("redeem carl's link = %d %s, want 201", rec.Code, rec.Body)
			}

			// The trail of bea's link, in order, and the one close.
			var got []string
			for _, e := range l.audit(t) {
				switch {
				case e.Subject == fmt.Sprintf("approval:%d", approvals[0]):
					got = append(got, e.Action)
				case e.Subject == fmt.Sprintf("invite:%d", beas.Invite.ID):
					_, reason, _ := strings.Cut(e.Detail, " reason=")
					got = append(got, strings.TrimSpace(e.Action+" "+reason))
				case e.Action == store.AuditInviteClosed:
					t.Errorf("another invite closed: %+v", e)
				}
			}
			got = slices.DeleteFunc(got, func(a string) bool { return a == "notify_sent" }) // sent beside the chain
			want := []string{store.AuditApprovalCreated, schema.AuditActionLinkRequested, store.AuditDecisionCast, store.AuditApprovalResolved,
				store.AuditInviteCreated, schema.AuditActionLinkRequestClaimed, store.AuditInviteClosed + " " + tt.reason}
			if !slices.Equal(got, want) {
				t.Errorf("trail = %q, want %q", got, want)
			}
		})
	}
}

// endedFixture is the link fixture with quinn, an operator who made a
// credential for rita and one for bea, whose request for a link is approved.
type endedFixture struct {
	*linkFixture
	quinn             int64
	forRita, forBea   schema.CredentialV1
	ritasTok, beasTok string
	request           schema.MemberLinkRequestV1
}

func newEndedFixture(t *testing.T) *endedFixture {
	t.Helper()
	ctx := context.Background()
	f := &endedFixture{linkFixture: newLinkFixture(t)}
	st := f.srv.store
	quinn, err := st.CreatePrincipal(ctx, store.PrincipalHuman, "quinn")
	if err != nil {
		t.Fatal(err)
	}
	f.quinn = quinn.ID
	if _, err := st.SetRole(ctx, fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, quinn.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	by := fmt.Sprintf("principal:%d", quinn.ID)
	if f.forRita, f.ritasTok, err = st.CreateCredential(ctx, by, f.rita.ID, "for rita", nil); err != nil {
		t.Fatal(err)
	}
	if f.forBea, f.beasTok, err = st.CreateCredential(ctx, by, f.bea.ID, "for bea", nil); err != nil {
		t.Fatal(err)
	}
	f.request = f.mustRequest(t)
	if rec := f.decide(t, f.ritaTok, f.request.ApprovalID, store.MemberLinkRequestApproveOption); rec.Code != http.StatusOK {
		t.Fatalf("rita's approval = %d %s", rec.Code, rec.Body)
	}
	f.waitPushes(t, 2, "the request and its approval")
	f.waitAudit(t, "notify_sent", 2)
	return f
}

// waitAudit waits for want rows of action, which are written beside a request.
func (f *endedFixture) waitAudit(t *testing.T, action string, want int) {
	t.Helper()
	for range 500 {
		if len(auditRows(t, f.authFixture, action)) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fewer than %d %s rows", want, action)
}

// sweep disables quinn and ends everything he issued, as root.
func (f *endedFixture) sweep() error {
	ctx := context.Background()
	root := fmt.Sprintf("principal:%d", f.root.ID)
	if _, err := f.srv.store.DisablePrincipal(ctx, root, f.quinn); err != nil {
		return err
	}
	_, err := f.srv.store.RevokeIssued(ctx, root, f.root.ID, f.quinn)
	return err
}

func (f *endedFixture) count(t *testing.T, query string) (n int) {
	t.Helper()
	if err := f.db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestEndedCredentialMakesNoInvite: each of the three writers of an invite asks
// in its transaction whether the credential it acts with is still live (issue
// #3556). Without that, a request authenticated just before a disable and a
// sweep left an open invite behind them. A refused one writes nothing, and a
// refused claim can still be made. A live credential, one whose expiry its use
// has just moved, and a caller with no credential work as before.
func TestEndedCredentialMakesNoInvite(t *testing.T) {
	ctx := context.Background()
	writers := []struct {
		name string
		do   func(f *endedFixture, acting func(schema.CredentialV1) context.Context) error
	}{
		{"CreateInvite", func(f *endedFixture, acting func(schema.CredentialV1) context.Context) error {
			_, err := f.srv.store.CreateInvite(acting(f.forRita), fmt.Sprintf("principal:%d", f.rita.ID), f.rita.ID,
				schema.CreateInviteRequestV1{Kind: schema.InviteKindOpen, Channels: []string{f.ch.Name}}, store.InviteOptions{}, time.Now())
			return err
		}},
		{"CreateMemberLink", func(f *endedFixture, acting func(schema.CredentialV1) context.Context) error {
			_, err := f.srv.store.CreateMemberLink(acting(f.forRita), fmt.Sprintf("principal:%d", f.rita.ID), f.rita.ID,
				schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, NeverExpires: true}, store.InviteOptions{}, time.Now())
			return err
		}},
		{"ClaimMemberLinkRequest", func(f *endedFixture, acting func(schema.CredentialV1) context.Context) error {
			_, err := f.srv.store.ClaimMemberLinkRequest(acting(f.forBea), fmt.Sprintf("principal:%d", f.bea.ID), f.request.ID, f.bea.ID, time.Now())
			return err
		}},
	}
	with := func(c schema.CredentialV1) context.Context { return store.WithActingCredential(ctx, c.ID) }
	exec := func(query string, args ...any) func(f *endedFixture) error {
		return func(f *endedFixture) error { _, err := f.db.Exec(query, args...); return err }
	}
	day := (24 * time.Hour).Milliseconds()
	for _, tt := range []struct {
		name   string
		before func(f *endedFixture) error
		acting func(schema.CredentialV1) context.Context
		want   error
	}{
		{"disabled and swept", (*endedFixture).sweep, with, store.ErrCredentialInvalid},
		{"expired", exec("UPDATE credentials SET expires_at = ?", time.Now().UnixMilli()-1), with, store.ErrCredentialInvalid},
		{"live", func(*endedFixture) error { return nil }, with, nil},
		{"renewed by its use", func(f *endedFixture) error {
			soon := time.Now().UnixMilli() + day
			if err := exec("UPDATE credentials SET renew_ms = ?, expires_at = ?", 30*day, soon)(f); err != nil {
				return err
			}
			for _, c := range []struct {
				id  int64
				tok string
			}{{f.forRita.ID, f.ritasTok}, {f.forBea.ID, f.beasTok}} {
				if _, err := f.srv.store.ResolveCredential(ctx, c.tok); err != nil {
					return err
				}
				var expires int64
				if err := f.db.QueryRow("SELECT expires_at FROM credentials WHERE id = ?", c.id).Scan(&expires); err != nil || expires <= soon {
					return fmt.Errorf("expires_at = %d, %w; want it moved past %d", expires, err, soon)
				}
			}
			return nil
		}, with, nil},
		{"no credential", (*endedFixture).sweep, func(schema.CredentialV1) context.Context { return ctx }, nil},
	} {
		for _, w := range writers {
			t.Run(tt.name+"/"+w.name, func(t *testing.T) {
				f := newEndedFixture(t)
				if err := tt.before(f); err != nil {
					t.Fatal(err)
				}
				invites, audit := f.count(t, "SELECT count(*) FROM invites"), f.count(t, "SELECT count(*) FROM audit_events")
				if err := w.do(f, tt.acting); !errors.Is(err, tt.want) {
					t.Fatalf("error = %v, want %v", err, tt.want)
				}
				made := f.count(t, "SELECT count(*) FROM invites") - invites
				if tt.want == nil {
					if made != 1 {
						t.Errorf("made %d invites, want 1", made)
					}
					return
				}
				if rows := f.count(t, "SELECT count(*) FROM audit_events") - audit; made != 0 || rows != 0 {
					t.Errorf("a refused write made %d invites and %d audit rows, want none", made, rows)
				}
				if n := f.count(t, "SELECT count(*) FROM member_link_requests WHERE claimed_at IS NOT NULL OR invite_id IS NOT NULL"); n != 0 {
					t.Error("the refused claim is recorded")
				}
				if _, err := f.srv.store.ClaimMemberLinkRequest(ctx, "system", f.request.ID, f.bea.ID, time.Now()); err != nil {
					t.Errorf("claim afterwards = %v", err)
				}
			})
		}
	}
}

// TestCredentialEndsDuringTheRequest: over REST, a credential that ends after
// the request was authenticated and its body read, and before the write, is
// answered as any dead one is: 401, with no invite and no audit row. The clock
// is what ends it: each of the two handlers reads it for the last time just
// before it calls the store. The claim can still be made with a live
// credential.
func TestCredentialEndsDuringTheRequest(t *testing.T) {
	for _, tt := range []struct {
		name, handler string
		do            func(t *testing.T, f *endedFixture) *httptest.ResponseRecorder
	}{
		{"POST /v2/invites", "handleCreateMemberLink", func(t *testing.T, f *endedFixture) *httptest.ResponseRecorder {
			return f.send(t, "POST", "/v2/invites", f.ritasTok, `{"kind":"member"}`, "")
		}},
		{"POST /v2/invites/requests/{id}/claim", "handleClaimLinkRequest", func(t *testing.T, f *endedFixture) *httptest.ResponseRecorder {
			return f.claim(t, f.beasTok, f.request.ID)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newEndedFixture(t)
			clock, reads, audit := f.srv.now, 0, 0
			f.srv.now = func() time.Time {
				pc, _, _, _ := runtime.Caller(1)
				if !strings.HasSuffix(runtime.FuncForPC(pc).Name(), "."+tt.handler) {
					return clock()
				}
				if reads++; reads == 2 { // the first is the rate limit's
					if err := f.sweep(); err != nil {
						t.Error(err)
					}
					audit = f.count(t, "SELECT count(*) FROM audit_events")
				}
				return clock()
			}
			rec := tt.do(t, f)
			f.srv.now = clock
			assertErrorBody(t, rec, http.StatusUnauthorized, "unauthenticated")
			if got := rec.Header().Get("WWW-Authenticate"); got == "" {
				t.Error("no WWW-Authenticate header")
			}
			if reads != 2 {
				t.Fatalf("the handler read the clock %d times, want 2", reads)
			}
			if n := f.count(t, "SELECT count(*) FROM audit_events") - audit; n != 0 {
				t.Errorf("the refused request wrote %d audit rows", n)
			}
			if n := f.count(t, "SELECT count(*) FROM invites"); n != 0 {
				t.Errorf("%d invites were made", n)
			}
			if rec := f.claim(t, f.beaTok, f.request.ID); rec.Code != http.StatusOK {
				t.Errorf("claim with a live credential = %d %s, want 200", rec.Code, rec.Body)
			}
		})
	}
}
