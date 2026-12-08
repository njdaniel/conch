package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestRecoveryCodeCommands(t *testing.T) {
	isolateConfig(t)
	t.Setenv("CONCH_TOKEN", fakeToken)
	const code = schema.RecoveryCodePrefix + "AAAAAAAAAAAAAAAAAAAAAA"
	const route = "/v1/password/recovery/codes"
	const auth = "Bearer " + fakeToken

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != route+"/redeem" && r.Header.Get("Authorization") != auth {
			t.Error("authenticated recovery code command did not use the account credential")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET " + route:
			_ = json.NewEncoder(w).Encode(schema.RecoveryCodeStatusV1{Remaining: 10})
		case "POST " + route:
			codes := make([]string, schema.RecoveryCodeCount)
			for i := range codes {
				codes[i] = code
			}
			_ = json.NewEncoder(w).Encode(schema.RecoveryCodeSetV1{Codes: codes})
		case "POST " + route + "/redeem":
			var req schema.RedeemRecoveryCodeRequestV1
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name != "root" || req.Code != code ||
				req.Password != memberPassword || req.TOTP != "123456" || r.Header.Get("Authorization") != "" {
				t.Error("reset did not send the expected anonymous request")
			}
			_ = json.NewEncoder(w).Encode(schema.PasswordUpdatedResponseV1{Revoked: 2})
		default:
			t.Error("unexpected recovery code route")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		args       []string
		input      string
		wantOutput string
	}{
		{[]string{"recovery-codes", "status"}, "", "10 recovery codes remaining\n"},
		{[]string{"recovery-codes", "generate"}, "", strings.Repeat(code+"\n", schema.RecoveryCodeCount)},
		{[]string{"reset-code", "--totp"}, "root\n" + code + "\n" + memberPassword + "\n123456\n",
			"Password reset. Sign in with your new password using conch login --password.\n"},
	} {
		var out, errOut bytes.Buffer
		if err := runPassword(context.Background(), append(tc.args, "--server", srv.URL), strings.NewReader(tc.input), &out, &errOut); err != nil {
			t.Fatal(err)
		}
		if out.String() != tc.wantOutput || strings.Contains(errOut.String(), code) || strings.Contains(errOut.String(), memberPassword) {
			t.Fatal("unexpected recovery code command output")
		}
	}
}

func TestGenerateRecoveryCodesRetriesAfterReauth(t *testing.T) {
	isolateConfig(t)
	t.Setenv("CONCH_TOKEN", fakeToken)
	reauthed := make(chan struct{}, 1)
	knownCode := schema.RecoveryCodePrefix + "AAAAAAAAAAAAAAAAAAAAAA"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/password/recovery/codes":
			select {
			case <-reauthed:
				codes := make([]string, schema.RecoveryCodeCount)
				for i := range codes {
					codes[i] = knownCode
				}
				_ = json.NewEncoder(w).Encode(schema.RecoveryCodeSetV1{Codes: codes})
			default:
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(schema.Error{Code: schema.ErrorCodeReauthRequired, Message: "recent proof needed"})
			}
		case "GET /v1/whoami":
			_ = json.NewEncoder(w).Encode(schema.WhoAmIResponseV1{ID: 2, Kind: schema.PrincipalHuman, Name: "ada"})
		case "POST /v1/reauth":
			var req schema.ReauthRequestV1
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Password != memberPassword {
				t.Error("incorrect reauth body")
			}
			reauthed <- struct{}{}
			_ = json.NewEncoder(w).Encode(schema.ReauthResponseV1{Until: schema.NewTimestamp(time.Now().Add(time.Minute))})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	var out, prompts bytes.Buffer
	if err := runPassword(context.Background(), []string{"recovery-codes", "generate", "--server", srv.URL},
		strings.NewReader(memberPassword+"\n"), &out, &prompts); err != nil {
		t.Fatal(err)
	}
	if out.String() != strings.Repeat(knownCode+"\n", schema.RecoveryCodeCount) || strings.Contains(prompts.String(), memberPassword) {
		t.Fatal("the client did not show the generated codes only after re-authenticating")
	}
}
