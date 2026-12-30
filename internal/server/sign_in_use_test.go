package server

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Issue #3638: a read of a sign-in with nothing due to note is answered while
// another connection holds the write lock, whatever the kind of sign-in.
// SQLite would keep a write waiting for the busy timeout of 5 s.
func TestReadsDoNotWaitForAWriter(t *testing.T) {
	for _, kind := range wakeCredentials() {
		t.Run(kind.name, func(t *testing.T) {
			f := newOperatorFixture(t)
			_, tok := kind.make(t, f)
			path, ok := testDBPaths.Load(f.srv)
			if !ok {
				t.Fatal("the fixture's database path is not recorded")
			}
			db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)&_txlock=immediate")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			tx, err := db.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()

			for _, route := range []string{"/v1/channels", "/v1/whoami"} {
				got := make(chan *httptest.ResponseRecorder, 1)
				go func() { got <- f.send(t, http.MethodGet, route, tok, "", "") }()
				select {
				case rec := <-got:
					if rec.Code != http.StatusOK {
						t.Errorf("GET %s = %d %s", route, rec.Code, rec.Body)
					}
				case <-time.After(3 * time.Second):
					t.Errorf("GET %s waits for the writer", route)
					<-got
				}
			}
		})
	}
}
