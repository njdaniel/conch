package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func renewalCredentialByID(t *testing.T, f *authFixture, principalID, credentialID int64) schema.CredentialV1 {
	t.Helper()
	list, err := f.srv.store.ListCredentials(context.Background(), principalID)
	if err != nil {
		t.Fatal(err)
	}
	for _, cred := range list {
		if cred.ID == credentialID {
			return cred
		}
	}
	t.Fatalf("credential %d not found for principal %d", credentialID, principalID)
	return schema.CredentialV1{}
}

func renewalRequestBody(t *testing.T, at time.Time) string {
	t.Helper()
	body, err := json.Marshal(schema.RenewCredentialRequestV1{ExpiresAt: schema.NewTimestamp(at)})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestRenewCredentialEndpointSuccessTable(t *testing.T) {
	for _, tt := range []struct {
		name       string
		newExpiry  func(time.Time, time.Time) time.Time
		wantAudits int
	}{
		{"extend", func(_, old time.Time) time.Time { return old.Add(time.Hour) }, 1},
		{"shorten", func(now, _ time.Time) time.Time { return now.Add(time.Hour) }, 1},
		{"identical", func(_, old time.Time) time.Time { return old }, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			logs := captureServerLogs(t)
			oldExpiry := schema.NewTimestamp(time.Now().Add(2 * time.Hour)).Time()
			cred, token := mustCredential(t, f, f.alice.ID, &oldExpiry)
			newExpiry := schema.NewTimestamp(tt.newExpiry(time.Now(), oldExpiry)).Time()
			rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/credentials/%d/renew", cred.ID), f.rootTok, renewalRequestBody(t, newExpiry))
			if rec.Code != http.StatusOK {
				t.Fatalf("renew = %d %s", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &keys); err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{"token", "token_hash", "hash", "credential"} {
				if _, found := keys[forbidden]; found {
					t.Errorf("response carries %q: %s", forbidden, rec.Body.String())
				}
			}
			got := decodeBody[schema.CredentialV1](t, rec)
			if got.ID != cred.ID || got.PrincipalID != cred.PrincipalID || got.Label != cred.Label ||
				!got.CreatedAt.Time().Equal(cred.CreatedAt.Time()) || got.ExpiresAt == nil || !got.ExpiresAt.Time().Equal(newExpiry) {
				t.Errorf("response = %+v, want the same credential with expiry %v", got, newExpiry)
			}
			if who := f.do(t, http.MethodGet, "/v1/whoami", token, ""); who.Code != http.StatusOK || decodeBody[schema.WhoAmIResponseV1](t, who).ID != f.alice.ID {
				t.Errorf("original bearer after renewal = %d %s", who.Code, who.Body.String())
			}
			var rows []store.AuditEvent
			for _, event := range f.auditOf(t, schema.AuditActionCredentialExtended) {
				if strings.HasPrefix(event.Detail, fmt.Sprintf("credential=%d ", cred.ID)) {
					rows = append(rows, event)
				}
			}
			if len(rows) != tt.wantAudits {
				t.Fatalf("renewal audits = %d, want %d", len(rows), tt.wantAudits)
			}
			if tt.wantAudits == 1 {
				canonical := func(at time.Time) string { return schema.NewTimestamp(at).Time().Format("2006-01-02T15:04:05.000Z") }
				want := fmt.Sprintf("credential=%d from=%s to=%s", cred.ID, canonical(oldExpiry), canonical(newExpiry))
				if rows[0].Actor != fmt.Sprintf("principal:%d", f.root.ID) || rows[0].Subject != fmt.Sprintf("principal:%d", f.alice.ID) || rows[0].Detail != want {
					t.Errorf("audit = %+v, want detail %q", rows[0], want)
				}
			}
			hash := sha256.Sum256([]byte(token))
			hashText := hex.EncodeToString(hash[:])
			for _, output := range []struct{ name, value string }{
				{"response", rec.Body.String()}, {"logs", logs.String()},
			} {
				if strings.Contains(output.value, token) || strings.Contains(output.value, hashText) {
					t.Errorf("%s contains the bearer or its hash", output.name)
				}
				if output.name == "logs" && strings.Contains(output.value, cred.Label) {
					t.Errorf("logs contain the credential label, which renewal does not need")
				}
			}
			for _, event := range rows {
				if strings.Contains(event.Detail, token) || strings.Contains(event.Detail, hashText) || strings.Contains(event.Detail, cred.Label) {
					t.Errorf("audit contains a secret or label: %+v", event)
				}
			}
		})
	}
}

func TestRenewCredentialEndpointLifecycleTable(t *testing.T) {
	for _, tt := range []struct {
		name       string
		prepare    func(*testing.T, *authFixture) (int64, int64)
		wantStatus int
		wantCode   string
	}{
		{"unknown", func(t *testing.T, f *authFixture) (int64, int64) {
			return f.alice.ID, 999999
		}, http.StatusNotFound, "credential_not_found"},
		{"revoked", func(t *testing.T, f *authFixture) (int64, int64) {
			expires := schema.NewTimestamp(time.Now().Add(time.Hour)).Time()
			cred, _ := mustCredential(t, f, f.alice.ID, &expires)
			if err := f.srv.store.RevokeCredential(context.Background(), "system", cred.ID); err != nil {
				t.Fatal(err)
			}
			return f.alice.ID, cred.ID
		}, http.StatusConflict, "credential_revoked"},
		{"expired", func(t *testing.T, f *authFixture) (int64, int64) {
			expires := time.Now().Add(20 * time.Millisecond)
			cred, _ := mustCredential(t, f, f.alice.ID, &expires)
			time.Sleep(time.Until(expires) + 20*time.Millisecond)
			return f.alice.ID, cred.ID
		}, http.StatusConflict, schema.ErrorCodeCredentialExpired},
		{"disabled", func(t *testing.T, f *authFixture) (int64, int64) {
			expires := schema.NewTimestamp(time.Now().Add(time.Hour)).Time()
			cred, _ := mustCredential(t, f, f.alice.ID, &expires)
			if _, err := f.srv.store.DisablePrincipal(context.Background(), "system", f.alice.ID); err != nil {
				t.Fatal(err)
			}
			return f.alice.ID, cred.ID
		}, http.StatusConflict, "principal_disabled"},
		{"stale auth generation", func(t *testing.T, f *authFixture) (int64, int64) {
			expires := schema.NewTimestamp(time.Now().Add(time.Hour)).Time()
			cred, _ := mustCredential(t, f, f.alice.ID, &expires)
			if _, err := f.srv.store.BumpAuthGeneration(context.Background(), "system", f.alice.ID, "test", time.Now()); err != nil {
				t.Fatal(err)
			}
			return f.alice.ID, cred.ID
		}, http.StatusConflict, "credential_revoked"},
		{"setup scope", func(t *testing.T, f *authFixture) (int64, int64) {
			token, err := f.srv.store.IssueSetupToken(context.Background(), f.root.ID, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			setup, err := f.srv.store.RedeemSetupToken(context.Background(), store.HashSetupToken(token.Token), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			return f.root.ID, setup.Credential.ID
		}, http.StatusConflict, "credential_revoked"},
		{"renewable", func(t *testing.T, f *authFixture) (int64, int64) {
			cred, _, err := f.srv.store.CreateRenewableCredential(context.Background(), "system", f.alice.ID, "renewable", 48*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			return f.alice.ID, cred.ID
		}, http.StatusConflict, schema.ErrorCodeCredentialNotFixedExpiry},
		{"idle bound", func(t *testing.T, f *authFixture) (int64, int64) {
			general, err := f.srv.store.ChannelByName(context.Background(), "general")
			if err != nil {
				t.Fatal(err)
			}
			guest := newGuest(t, f.srv, "visitor", time.Hour, 2*time.Hour, general.ID)
			return guest.Principal.ID, guest.Credential.ID
		}, http.StatusConflict, schema.ErrorCodeCredentialNotFixedExpiry},
		{"no expiry", func(t *testing.T, f *authFixture) (int64, int64) {
			_, id, err := f.srv.store.ResolveCredentialDetail(context.Background(), f.aliceTok)
			if err != nil {
				t.Fatal(err)
			}
			return f.alice.ID, id
		}, http.StatusConflict, schema.ErrorCodeCredentialNotFixedExpiry},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			principalID, credentialID := tt.prepare(t, f)
			var before *schema.Timestamp
			if tt.wantCode != "credential_not_found" {
				before = renewalCredentialByID(t, f, principalID, credentialID).ExpiresAt
			}
			rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/credentials/%d/renew", credentialID), f.rootTok, renewalRequestBody(t, time.Now().Add(4*time.Hour)))
			assertErrorBody(t, rec, tt.wantStatus, tt.wantCode)
			if before != nil {
				after := renewalCredentialByID(t, f, principalID, credentialID).ExpiresAt
				if after == nil || !after.Time().Equal(before.Time()) {
					t.Errorf("refusal changed expiry from %v to %v", before, after)
				}
			}
			if rows := f.auditOf(t, schema.AuditActionCredentialExtended); len(rows) != 0 {
				t.Errorf("refusal wrote renewal audits: %+v", rows)
			}
		})
	}
}

func TestRenewCredentialEndpointRequestTable(t *testing.T) {
	future := time.Now().Add(4 * time.Hour).UTC().Truncate(time.Millisecond)
	valid := renewalRequestBody(t, future)
	for _, tt := range []struct {
		name, id, body string
		wantStatus     int
		wantCode       string
	}{
		{"zero id", "0", valid, http.StatusBadRequest, "invalid_request"},
		{"negative id", "-1", valid, http.StatusBadRequest, "invalid_request"},
		{"bad id", "abc", valid, http.StatusBadRequest, "invalid_request"},
		{"empty body", "1", "", http.StatusBadRequest, "invalid_request"},
		{"null body", "1", "null", http.StatusBadRequest, "invalid_request"},
		{"missing expiry", "1", `{}`, http.StatusBadRequest, "invalid_request"},
		{"null expiry", "1", `{"expires_at":null}`, http.StatusBadRequest, "invalid_request"},
		{"malformed", "1", `{`, http.StatusBadRequest, "invalid_request"},
		{"bad timestamp", "1", `{"expires_at":"tomorrow"}`, http.StatusBadRequest, "invalid_request"},
		{"unknown field", "1", `{"expires_at":"` + future.Format(time.RFC3339) + `","token":"steal"}`, http.StatusBadRequest, "invalid_request"},
		{"trailing JSON", "1", valid + `{}`, http.StatusBadRequest, "invalid_request"},
		{"past deadline", "1", renewalRequestBody(t, time.Now().Add(-time.Hour)), http.StatusBadRequest, "invalid_request"},
		{"deadline at now", "1", `{"expires_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`, http.StatusBadRequest, "invalid_request"},
		{"too large", "1", strings.Repeat(" ", int(maxMessageBodyBytes)+1) + valid, http.StatusRequestEntityTooLarge, "request_too_large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			rec := f.do(t, http.MethodPost, "/v1/credentials/"+tt.id+"/renew", f.rootTok, tt.body)
			assertErrorBody(t, rec, tt.wantStatus, tt.wantCode)
			if rows := f.auditOf(t, schema.AuditActionCredentialExtended); len(rows) != 0 {
				t.Errorf("bad request wrote renewal audits: %+v", rows)
			}
		})
	}
}

func TestRenewCredentialEndpointAuthentication(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	expires := schema.NewTimestamp(time.Now().Add(time.Hour)).Time()
	cred, _ := mustCredential(t, f, f.alice.ID, &expires)
	path := fmt.Sprintf("/v1/credentials/%d/renew", cred.ID)
	body := renewalRequestBody(t, time.Now().Add(2*time.Hour))
	assertErrorBody(t, f.do(t, http.MethodPost, path, "", body), http.StatusUnauthorized, "unauthenticated")
	assertErrorBody(t, f.do(t, http.MethodPost, path, f.botTok, body), http.StatusForbidden, "forbidden")
	if rec := f.do(t, http.MethodPost, path, f.rootTok, body); rec.Code != http.StatusOK {
		t.Errorf("script credential = %d %s", rec.Code, rec.Body)
	}
}

func TestRenewCredentialEndpointAuthOff(t *testing.T) {
	f := newAuthFixture(t, AuthOff)
	expires := schema.NewTimestamp(time.Now().Add(time.Hour)).Time()
	cred, _ := mustCredential(t, f, f.alice.ID, &expires)
	rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/credentials/%d/renew", cred.ID), "", renewalRequestBody(t, time.Now().Add(2*time.Hour)))
	if rec.Code != http.StatusOK {
		t.Fatalf("AuthOff renewal = %d %s", rec.Code, rec.Body)
	}
	rows := f.auditOf(t, schema.AuditActionCredentialExtended)
	if len(rows) != 1 || rows[0].Actor != "system" {
		t.Errorf("AuthOff renewal audit = %+v, want the system actor", rows)
	}
}

func TestRenewCredentialEndpointKeepsKeptHardBound(t *testing.T) {
	f := newOperatorFixture(t)
	secret := f.enrolOperator(t, f.root.ID)
	kept := keptSignIn(t, f, secret)
	hard := kept.Credential.ExpiresAt.Time()
	rec := f.send(t, http.MethodPost, fmt.Sprintf("/v1/credentials/%d/renew", kept.Credential.ID), f.rootTok,
		renewalRequestBody(t, hard.Add(24*time.Hour)), "")
	assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeCredentialNotFixedExpiry)
	after := renewalCredentialByID(t, f.authFixture, f.root.ID, kept.Credential.ID)
	if after.ExpiresAt == nil || !after.ExpiresAt.Time().Equal(hard) || after.Kept == nil || !*after.Kept || after.IdleExpiresAt == nil {
		t.Errorf("kept credential after refusal = %+v, want its original bounds", after)
	}
	if rows := f.auditOf(t, schema.AuditActionCredentialExtended); len(rows) != 0 {
		t.Errorf("kept refusal wrote renewal audits: %+v", rows)
	}
}

func TestRenewCredentialEndpointAgentGrantCoverage(t *testing.T) {
	f := newAdminFixture(t)
	approval, err := f.srv.store.CreateChannel(context.Background(), "bot-approvals")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = f.srv.store.PutAgentManifest(context.Background(), fmt.Sprintf("principal:%d", f.root.ID), f.bot.ID, schema.PutAgentManifestRequestV1{
		DisplayName: "bot", Tier: schema.AgentTierA, Capabilities: []schema.Capability{schema.CapabilityMessagesRead},
		Channels:    []schema.ChannelGrant{{ChannelID: approval.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}},
		Permissions: []schema.Permission{schema.PermReadAuditLog}, Admin: &schema.AgentAdminV1{ApprovalChannelID: approval.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	expires := schema.NewTimestamp(time.Now().Add(time.Hour)).Time()
	cred, _ := mustCredential(t, f.authFixture, f.bot.ID, &expires)
	path := fmt.Sprintf("/v1/credentials/%d/renew", cred.ID)
	body := renewalRequestBody(t, time.Now().Add(2*time.Hour))
	assertErrorBody(t, f.do(t, http.MethodPost, path, f.op2Tok, body), http.StatusForbidden, schema.ErrorCodePermissionDenied)
	if after := renewalCredentialByID(t, f.authFixture, f.bot.ID, cred.ID).ExpiresAt; after == nil || !after.Time().Equal(expires) {
		t.Errorf("grant refusal changed expiry to %v", after)
	}
	if rec := f.do(t, http.MethodPost, path, f.rootTok, body); rec.Code != http.StatusOK {
		t.Errorf("owner renewal = %d %s", rec.Code, rec.Body)
	}
}

func TestRenewCredentialEndpointAuthorityWriteRaces(t *testing.T) {
	t.Run("permission lost after the route guard", func(t *testing.T) {
		f := newAdminFixture(t)
		expires := schema.NewTimestamp(time.Now().Add(time.Hour)).Time()
		cred, _ := mustCredential(t, f.authFixture, f.alice.ID, &expires)
		rec := f.doRacing(t, http.MethodPost, fmt.Sprintf("/v1/credentials/%d/renew", cred.ID), f.op2Tok,
			renewalRequestBody(t, time.Now().Add(2*time.Hour)), func() {
				f.setOperatorCells(t, false, schema.PermActAsMembers)
			})
		assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodePermissionDenied)
		if after := renewalCredentialByID(t, f.authFixture, f.alice.ID, cred.ID).ExpiresAt; after == nil || !after.Time().Equal(expires) {
			t.Errorf("lost-permission refusal changed expiry to %v", after)
		}
	})
	t.Run("owner standing lost after the route guard", func(t *testing.T) {
		f := newAdminFixture(t)
		expires := schema.NewTimestamp(time.Now().Add(time.Hour)).Time()
		cred, _ := mustCredential(t, f.authFixture, f.root.ID, &expires)
		rec := f.doRacing(t, http.MethodPost, fmt.Sprintf("/v1/credentials/%d/renew", cred.ID), f.own2Tok,
			renewalRequestBody(t, time.Now().Add(2*time.Hour)), func() {
				no := false
				if _, err := f.srv.store.SetRole(context.Background(), fmt.Sprintf("principal:%d", f.root.ID), f.root.ID, f.own2.ID, store.RoleOperator, &no); err != nil {
					t.Fatal(err)
				}
			})
		assertErrorBody(t, rec, http.StatusNotFound, "credential_not_found")
		if after := renewalCredentialByID(t, f.authFixture, f.root.ID, cred.ID).ExpiresAt; after == nil || !after.Time().Equal(expires) {
			t.Errorf("lost-owner refusal changed expiry to %v", after)
		}
	})
}

func TestRenewCredentialStaysOutOfTheAdminCatalog(t *testing.T) {
	for _, front := range []doorFront{restDoor, mcpDoor} {
		t.Run(front.name, func(t *testing.T) {
			d := newDoorFixture(t, schema.PermReadAuditLog)
			code, raw := front.describe(t, d)
			if code != "ok" {
				t.Fatalf("describe = %s %s", code, raw)
			}
			var catalog schema.AdminCatalogResponseV1
			if err := json.Unmarshal(raw, &catalog); err != nil {
				t.Fatal(err)
			}
			for _, entry := range catalog.Actions {
				if entry.Action == schema.AdminAction("renew_credential") || strings.Contains(entry.Route, "/renew") {
					t.Errorf("renewal is exposed in the admin catalog: %+v", entry)
				}
			}
			code, _ = front.submit(t, d, schema.AdminAction("renew_credential"), principalTarget(d.alice.ID), `{"expires_at":"2100-01-01T00:00:00.000Z"}`, "")
			if code != schema.ErrorCodeAdminActionUnknown {
				t.Errorf("submit renew_credential = %q, want %q", code, schema.ErrorCodeAdminActionUnknown)
			}
		})
	}
}
