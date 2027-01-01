package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Over REST, a credential that ends after the request was authenticated and its
// body read, and before the write, is answered as any dead one is: 401, with no
// link and no audit row (issue #3673). The clock is what ends it: each of the
// three handlers reads it for the last time just before it calls the store.
func TestCredentialEndsBeforeALinkIsWritten(t *testing.T) {
	tests := []struct {
		name, handler string
		// ask returns the path, and the token the request is made with: none
		// for a second credential of the owner, whose last one cannot be revoked.
		ask func(t *testing.T, f *recoveryFixture) (string, string)
	}{
		{"sign-in link", "handleCreateSignInLink", func(_ *testing.T, f *recoveryFixture) (string, string) {
			return fmt.Sprintf("/v1/principals/%d/sign-in-links", f.alice.ID), ""
		}},
		{"device link", "handleCreateDeviceLink", func(t *testing.T, f *recoveryFixture) (string, string) {
			_, tok := f.provenSession(t, "alice", alicePassword)
			return "/v1/sign-in-links/mine", tok
		}},
		{"conversion permit", "handleCreateConversionPermit", func(t *testing.T, f *recoveryFixture) (string, string) {
			g := newGuest(t, f.srv, "", time.Hour, time.Hour)
			return fmt.Sprintf("/v1/guests/%d/conversion-permit", g.Principal.ID), ""
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			path, token := tt.ask(t, f)
			if token == "" {
				_, tok, err := f.srv.store.CreateCredential(context.Background(), "system", f.root.ID, "second", nil)
				if err != nil {
					t.Fatal(err)
				}
				token = tok
			}
			credID := f.credentialID(t, token)
			dbPath, ok := testDBPaths.Load(f.srv)
			if !ok {
				t.Fatal("no database path for the test server")
			}
			db, err := sql.Open("sqlite", "file:"+dbPath.(string)+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			links := func() int { return countRows(t, db, "SELECT count(*) FROM sign_in_links") }
			clock, reads, made, audit := f.srv.now, 0, links(), 0
			f.srv.now = func() time.Time {
				pc, _, _, _ := runtime.Caller(1)
				if !strings.HasSuffix(runtime.FuncForPC(pc).Name(), "."+tt.handler) {
					return clock()
				}
				if reads++; reads == 2 { // the first is the rate limit's
					if err := f.srv.store.RevokeCredential(context.Background(), "system", credID); err != nil {
						t.Error(err)
					}
					audit = len(f.audit(t))
				}
				return clock()
			}
			rec := f.do(t, "POST", path, token, `{}`)
			f.srv.now = clock
			assertErrorBody(t, rec, http.StatusUnauthorized, "unauthenticated")
			if rec.Header().Get("WWW-Authenticate") == "" {
				t.Error("no WWW-Authenticate header")
			}
			if reads != 2 {
				t.Fatalf("the handler read the clock %d times, want 2", reads)
			}
			if n := links() - made; n != 0 {
				t.Errorf("the refused request made %d links", n)
			}
			if n := len(f.audit(t)) - audit; n != 0 {
				t.Errorf("the refused request wrote %d audit rows", n)
			}
		})
	}
}
