package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// limitedLinkBody is a POST /v2/invites body: expiresIn from the server's
// clock when non-zero, maxUses when non-zero, and the extra JSON members
// given.
func limitedLinkBody(f *operatorFixture, expiresIn time.Duration, maxUses int, extra ...string) string {
	parts := []string{`"kind":"member"`}
	if expiresIn != 0 {
		parts = append(parts, fmt.Sprintf(`"expires_at":%q`, f.srv.now().Add(expiresIn).UTC().Format(time.RFC3339Nano)))
	}
	if maxUses != 0 {
		parts = append(parts, fmt.Sprintf(`"max_uses":%d`, maxUses))
	}
	parts = append(parts, extra...)
	return "{" + strings.Join(parts, ",") + "}"
}

// openLimitedLinks makes n links for the operator through the store, with a
// proof's options: limited in shape when limited is true, else unlimited.
// A limited one expires expiresIn from now, or at the server's default when
// expiresIn is 0.
func openLimitedLinks(t *testing.T, f *operatorFixture, n int, limited bool, expiresIn time.Duration) {
	t.Helper()
	for range n {
		req := schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, NeverExpires: !limited}
		if limited {
			uses := int64(store.LimitedLinkMaxUses)
			req.MaxUses = &uses
			if expiresIn != 0 {
				at := schema.NewTimestamp(f.srv.now().Add(expiresIn))
				req.ExpiresAt = &at
			}
		}
		if _, err := f.srv.store.CreateMemberLink(context.Background(), "system", f.root.ID, req, store.InviteOptions{Allowance: f.srv.cfg.InviteAllowance}, f.srv.now()); err != nil {
			t.Fatal(err)
		}
	}
}

// memberLinkCount is how many links the operator has made.
func memberLinkCount(t *testing.T, f *operatorFixture) int {
	t.Helper()
	links, err := f.srv.store.ListMemberLinks(context.Background(), f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	return len(links)
}

// An operator's browser session makes a limited member link without a
// recent proof of password and code (issue #2830): expiring within 30 days,
// at most 10 uses, no landing channels, fewer open limited links than the
// member allowance. Anything else is still 403 reauth_required, audited, and
// makes nothing; with a proof every row is made. The audit row of a link made
// without a proof says so.
func TestOperatorLimitedLinkWithoutProof(t *testing.T) {
	const day = 24 * time.Hour
	tests := []struct {
		name string
		// setup runs before the request, at the fixture's clock, with the
		// operator's session.
		setup func(t *testing.T, f *operatorFixture, session string)
		body  func(f *operatorFixture) string
		// limited is whether the session without a proof is let make it.
		limited bool
	}{
		{"7 days, 5 uses", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5) }, true},
		{"the server's default expiry, 10 uses", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 0, 10) }, true},
		{"30 days to the second, 1 use", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 30*day, 1) }, true},
		{"never_expires", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 0, 5, `"never_expires":true`) }, false},
		{"no expiry: the default is 0 and none is named", func(t *testing.T, f *operatorFixture, _ string) {
			f.exec(t, "INSERT OR REPLACE INTO server_settings (key, value, updated_at) VALUES ('member_link_default_expiry_seconds', '0', 0)")
		}, func(f *operatorFixture) string { return limitedLinkBody(f, 0, 5) }, false},
		{"the default is longer than 30 days and none is named", func(t *testing.T, f *operatorFixture, _ string) {
			f.exec(t, "INSERT OR REPLACE INTO server_settings (key, value, updated_at) VALUES ('member_link_default_expiry_seconds', ?, 0)", fmt.Sprint(int64(31*day/time.Second)))
		}, func(f *operatorFixture) string { return limitedLinkBody(f, 0, 5) }, false},
		// A browser clock ahead of the server's: 5 minutes of slack.
		{"30 days and 2 minutes, within the clock slack", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 30*day+2*time.Minute, 5) }, true},
		{"30 days and 6 minutes, past the clock slack", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 30*day+6*time.Minute, 5) }, false},
		{"no max_uses", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 0) }, false},
		{"max_uses null", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 0, `"max_uses":null`) }, false},
		{"the default credential lifetime, named", nil, func(f *operatorFixture) string {
			return limitedLinkBody(f, 7*day, 5, fmt.Sprintf(`"credential_lifetime_seconds":%d`, schema.DefaultInviteCredentialLifetimeSeconds))
		}, true},
		{"a credential lifetime past the default", nil, func(f *operatorFixture) string {
			return limitedLinkBody(f, 7*day, 5, fmt.Sprintf(`"credential_lifetime_seconds":%d`, schema.DefaultInviteCredentialLifetimeSeconds+1))
		}, false},
		{"11 uses", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 11) }, false},
		{"a landing channel", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5, `"landing_channels":["general"]`) }, false},
		{"a private landing channel", nil, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5, `"landing_channels":["blue"]`) }, false},
		{"open limited links one short of the allowance", func(t *testing.T, f *operatorFixture, _ string) {
			openLimitedLinks(t, f, store.DefaultPersonalInviteAllowance-1, true, 0)
		}, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5) }, true},
		{"open limited links at the allowance", func(t *testing.T, f *operatorFixture, _ string) {
			openLimitedLinks(t, f, store.DefaultPersonalInviteAllowance, true, 0)
		}, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5) }, false},
		{"open unlimited links do not count", func(t *testing.T, f *operatorFixture, _ string) {
			openLimitedLinks(t, f, store.DefaultPersonalInviteAllowance, false, 0)
		}, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5) }, true},
		{"limited links made within the clock slack count", func(t *testing.T, f *operatorFixture, _ string) {
			openLimitedLinks(t, f, store.DefaultPersonalInviteAllowance, true, 30*day+2*time.Minute)
		}, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5) }, false},
		{"at the allowance, one closed through the API, then made", func(t *testing.T, f *operatorFixture, session string) {
			openLimitedLinks(t, f, store.DefaultPersonalInviteAllowance, true, 0)
			links, err := f.srv.store.ListMemberLinks(context.Background(), f.root.ID)
			if err != nil || len(links) == 0 {
				t.Fatalf("links %v: %v", links, err)
			}
			if rec := f.send(t, "DELETE", fmt.Sprintf("/v1/invites/%d", links[0].ID), session, "", ""); rec.Code != http.StatusNoContent {
				t.Fatalf("close = %d %s", rec.Code, rec.Body)
			}
		}, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5) }, true},
		{"limited links closed or expired do not count", func(t *testing.T, f *operatorFixture, _ string) {
			openLimitedLinks(t, f, store.DefaultPersonalInviteAllowance, true, 0)
			f.exec(t, "UPDATE invites SET closed_at = ? WHERE created_by = ?", f.srv.now().UnixMilli(), f.root.ID)
		}, func(f *operatorFixture) string { return limitedLinkBody(f, 7*day, 5) }, true},
	}
	for _, tt := range tests {
		for _, proof := range []bool{false, true} {
			name := tt.name + ", no proof"
			if proof {
				name = tt.name + ", with a proof"
			}
			t.Run(name, func(t *testing.T) {
				f := newOperatorFixture(t)
				secret := f.enrolOperator(t, f.root.ID)
				_, session := f.operatorSession(t, secret)
				// The sign-in's own proof (issue #1033) runs out first.
				f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
				if proof {
					if rec := f.reauthOp(t, session, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
						t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
					}
				}
				if tt.setup != nil {
					tt.setup(t, f, session)
				}
				before := memberLinkCount(t, f)
				denied := len(auditRows(t, f.authFixture, "access_denied"))
				rec := f.send(t, "POST", "/v2/invites", session, tt.body(f), "")
				if !proof && !tt.limited {
					assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeReauthRequired)
					if n := memberLinkCount(t, f); n != before {
						t.Errorf("a refused link was made: %d links, was %d", n, before)
					}
					rows := auditRows(t, f.authFixture, "access_denied")
					if len(rows) != denied+1 || !strings.Contains(rows[0].Detail, schema.ErrorCodeReauthRequired) {
						t.Errorf("the refusal was not audited as reauth_required: %+v", rows)
					}
					return
				}
				if rec.Code != http.StatusCreated {
					t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body)
				}
				id := decodeBody[schema.CreateInviteResponseV2](t, rec).Invite.ID
				var row *store.AuditEvent
				for _, r := range auditRows(t, f.authFixture, store.AuditInviteCreated) {
					if strings.Contains(r.Detail, fmt.Sprintf("invite=%d ", id)) {
						row = &r
						break
					}
				}
				if row == nil {
					t.Fatalf("no invite_created row for invite %d", id)
				}
				word := "reauth=" + store.ReauthLimitedLink
				if got := strings.Contains(row.Detail, word); got != !proof {
					t.Errorf("invite_created detail %q: has %s = %v, want %v", row.Detail, word, got, !proof)
				}
			})
		}
	}
}

// Members, scripts and agents are as before issue #2830: a member's browser
// session and an operator's script credential make an unlimited link with no
// proof and no reauth word in the audit, and an agent is refused for what it
// is, never asked for a proof.
func TestUnlimitedLinksOutsideTheOperatorSession(t *testing.T) {
	f := newOperatorFixture(t)
	ctx := context.Background()
	if _, err := f.srv.store.SetMayInvite(ctx, "system", f.alice.ID, true); err != nil {
		t.Fatal(err)
	}
	_, aliceSession, err := f.srv.store.CreateRenewableCredential(ctx, "system", f.alice.ID, "browser", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		token    string
		body     string
		want     int
		wantCode string
	}{
		{"member's browser session, no limit", aliceSession, `{"kind":"member"}`, http.StatusCreated, ""},
		{"operator's script credential, never expires", f.rootTok, `{"kind":"member","never_expires":true}`, http.StatusCreated, ""},
		{"operator's script credential, a landing channel", f.rootTok, `{"kind":"member","landing_channels":["general"]}`, http.StatusCreated, ""},
		{"agent", f.botTok, `{"kind":"member","never_expires":true}`, http.StatusForbidden, schema.ErrorCodeHumanRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.send(t, "POST", "/v2/invites", tt.token, tt.body, "")
			if tt.want != http.StatusCreated {
				assertErrorBody(t, rec, tt.want, tt.wantCode)
				return
			}
			if rec.Code != http.StatusCreated {
				t.Fatalf("status = %d %s", rec.Code, rec.Body)
			}
			id := decodeBody[schema.CreateInviteResponseV2](t, rec).Invite.ID
			for _, r := range auditRows(t, f.authFixture, store.AuditInviteCreated) {
				if strings.Contains(r.Detail, fmt.Sprintf("invite=%d ", id)) && strings.Contains(r.Detail, "reauth=") {
					t.Errorf("invite_created detail %q carries a reauth word", r.Detail)
				}
			}
		})
	}
}

// The gate hands the decision to a handler only on a route whose handler
// reads the mark (proofDeferringRoutes): the rule on any other route refuses
// as reauthOperators does, and the handler is never reached.
func TestProofDeferralFailsClosed(t *testing.T) {
	f := newOperatorFixture(t)
	tests := []struct {
		pattern  string
		deferred bool
	}{
		{"POST /v2/invites", true},
		{"POST /v1/principals/{id}/credentials", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			reached, marked := false, false
			h := f.srv.recentAuthGate(reauthOperatorsUnlessLimited, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached, marked = true, proofDeferred(r.Context())
				w.WriteHeader(http.StatusNoContent)
			}))
			req := httptest.NewRequest("POST", "/x", nil)
			req.Pattern = tt.pattern
			ctx := withRequestCredential(withCaller(req.Context(), f.root), store.RequestCredential{ID: 1, Session: true})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(ctx))
			if reached != tt.deferred || marked != tt.deferred {
				t.Errorf("handler reached %v, marked %v; want %v", reached, marked, tt.deferred)
			}
			if !tt.deferred {
				assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeReauthRequired)
			}
		})
	}
}

// sessionWithoutProof enrols root, signs in and lets the sign-in's own proof
// (issue #1033) run out, and returns the session and the secret.
func sessionWithoutProof(t *testing.T, f *operatorFixture) (string, []byte) {
	t.Helper()
	secret := f.enrolOperator(t, f.root.ID)
	_, session := f.operatorSession(t, secret)
	f.advance(schema.RecentAuthLifetimeSeconds * time.Second)
	return session, secret
}

// Two limited links asked for at once, one short of the allowance: the
// count and the insert are one transaction, so exactly one is made and the
// other is asked for a proof.
func TestLimitedLinksAtOnceKeepTheAllowance(t *testing.T) {
	f := newOperatorFixture(t)
	session, _ := sessionWithoutProof(t, f)
	openLimitedLinks(t, f, store.DefaultPersonalInviteAllowance-1, true, 0)
	body := limitedLinkBody(f, 7*24*time.Hour, 5)
	codes := make([]int, 2)
	errCodes := make([]string, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := f.send(t, "POST", "/v2/invites", session, body, "")
			codes[i] = rec.Code
			if rec.Code != http.StatusCreated {
				errCodes[i] = decodeBody[schema.Error](t, rec).Code
			}
		}()
	}
	wg.Wait()
	made, refused := 0, 0
	for i, c := range codes {
		switch {
		case c == http.StatusCreated:
			made++
		case c == http.StatusForbidden && errCodes[i] == schema.ErrorCodeReauthRequired:
			refused++
		}
	}
	if made != 1 || refused != 1 {
		t.Errorf("answers %v %v, want one 201 and one 403 reauth_required", codes, errCodes)
	}
	if n := memberLinkCount(t, f); n != store.DefaultPersonalInviteAllowance {
		t.Errorf("%d links, want %d", n, store.DefaultPersonalInviteAllowance)
	}
}

// A link refused for want of a proof gives its creation token back: with one
// creation allowed, the operator is asked for a proof, re-authenticates and
// makes the link, rather than being told to wait.
func TestLinkNeedingProofRefundsTheCreation(t *testing.T) {
	f := newOperatorFixture(t)
	limits := looseInviteLimits()
	limits.createPerPrincipal = inviteLimit{"create_per_principal", 1, time.Hour}
	f.srv.setInviteLimits(limits)
	session, secret := sessionWithoutProof(t, f)
	unlimited := `{"kind":"member","never_expires":true}`
	assertErrorBody(t, f.send(t, "POST", "/v2/invites", session, unlimited, ""), http.StatusForbidden, schema.ErrorCodeReauthRequired)
	if rec := f.reauthOp(t, session, rootPassword, f.code(secret)); rec.Code != http.StatusOK {
		t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
	}
	if rec := f.send(t, "POST", "/v2/invites", session, unlimited, ""); rec.Code != http.StatusCreated {
		t.Fatalf("after the proof = %d %s, want 201", rec.Code, rec.Body)
	}
	// The one creation is spent now: the limit still holds.
	if rec := f.send(t, "POST", "/v2/invites", session, unlimited, ""); rec.Code != http.StatusTooManyRequests {
		t.Errorf("a second creation = %d %s, want 429", rec.Code, rec.Body)
	}
}
