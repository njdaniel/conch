package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// Over REST, a credential that ends after the request was authenticated and
// before the write is answered as any dead one is: 401, and no credential,
// hook, expiry or audit row changes (issue #3913). A live one still makes each
// of them, and may renew or rotate itself.
func TestCredentialEndsBeforeACredentialOrHookIsWritten(t *testing.T) {
	type target struct{ owner, cred, other int64 }
	renewal := fmt.Sprintf(`{"expires_at":%q}`, time.Now().Add(72*time.Hour).UTC().Format(time.RFC3339))
	tests := []struct {
		name string
		ask  func(x target) (method, path, body string)
		ok   int
		// self says the request acts on the credential it is made with.
		self bool
	}{
		{"create a credential", func(x target) (string, string, string) {
			return "POST", fmt.Sprintf("/v1/principals/%d/credentials", x.owner), `{"label":"new"}`
		}, http.StatusCreated, false},
		{"create a renewable credential", func(x target) (string, string, string) {
			return "POST", fmt.Sprintf("/v1/principals/%d/credentials", x.owner), `{"label":"new","renew_lifetime_seconds":604800}`
		}, http.StatusCreated, false},
		{"renew a credential", func(x target) (string, string, string) {
			return "POST", fmt.Sprintf("/v1/credentials/%d/renew", x.other), renewal
		}, http.StatusOK, false},
		{"renew the credential asked with", func(x target) (string, string, string) {
			return "POST", fmt.Sprintf("/v1/credentials/%d/renew", x.cred), renewal
		}, http.StatusOK, true},
		{"rotate a credential", func(x target) (string, string, string) {
			return "POST", fmt.Sprintf("/v1/credentials/%d/rotate", x.other), ""
		}, http.StatusCreated, false},
		{"rotate the credential asked with", func(x target) (string, string, string) {
			return "POST", fmt.Sprintf("/v1/credentials/%d/rotate", x.cred), ""
		}, http.StatusCreated, true},
		{"create a hook", func(x target) (string, string, string) {
			return "POST", "/v1/hooks", fmt.Sprintf(`{"channel":"general","principal":%d}`, x.owner)
		}, http.StatusCreated, false},
	}
	for _, tt := range tests {
		for _, ends := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/ends=%v", tt.name, ends), func(t *testing.T) {
				f := newRecoveryFixture(t)
				ctx := context.Background()
				day := time.Now().Add(24 * time.Hour)
				// A second credential of the owner's, whose last cannot be revoked.
				cred, token, err := f.srv.store.CreateCredential(ctx, "system", f.root.ID, "acting", &day)
				if err != nil {
					t.Fatal(err)
				}
				other, _, err := f.srv.store.CreateCredential(ctx, "system", f.alice.ID, "other", &day)
				if err != nil {
					t.Fatal(err)
				}
				method, path, body := tt.ask(target{owner: f.alice.ID, cred: cred.ID, other: other.ID})
				dbPath, ok := testDBPaths.Load(f.srv)
				if !ok {
					t.Fatal("no database path for the test server")
				}
				db, err := sql.Open("sqlite", "file:"+dbPath.(string)+"?_pragma=busy_timeout(5000)")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				state := func() string {
					var creds string
					if err := db.QueryRow(`SELECT group_concat(id || ':' || ifnull(expires_at, '') || ':' || ifnull(revoked_at, ''), ' ')
						FROM (SELECT * FROM credentials ORDER BY id)`).Scan(&creds); err != nil {
						t.Fatal(err)
					}
					return fmt.Sprintf("%s hooks=%d audit=%d", creds, countRows(t, db, "SELECT count(*) FROM hooks"), len(f.audit(t)))
				}
				was, reached := "", false
				f.srv.beforeAuthorityWrite = func() {
					reached = true
					if ends {
						if err := f.srv.store.RevokeCredential(ctx, "system", cred.ID); err != nil {
							t.Error(err)
						}
					}
					was = state()
				}
				rec := f.do(t, method, path, token, body)
				if !reached {
					t.Fatalf("the write was not reached: %d %s", rec.Code, rec.Body)
				}
				if !ends {
					if rec.Code != tt.ok {
						t.Fatalf("with a live credential = %d %s, want %d", rec.Code, rec.Body, tt.ok)
					}
					if state() == was {
						t.Error("nothing was written")
					}
					return
				}
				assertErrorBody(t, rec, http.StatusUnauthorized, "unauthenticated")
				if rec.Header().Get("WWW-Authenticate") == "" {
					t.Error("no WWW-Authenticate header")
				}
				if got := state(); got != was {
					t.Errorf("a refused request changed\nbefore %s\nafter  %s", was, got)
				}
			})
		}
	}
}
