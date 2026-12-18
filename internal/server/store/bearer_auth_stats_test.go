package store

import (
	"database/sql"
	"testing"
	"testing/synctest"
	"time"
)

// DBStatsForTest lets the external store benchmark drive the HTTP server and
// inspect the same SQLite pool the server uses.
func (s *Store) DBStatsForTest() sql.DBStats { return s.db.Stats() }

// SetMaxIdleConnsForTest lets the benchmark compare caps on the same store.
func (s *Store) SetMaxIdleConnsForTest(n int) { s.db.SetMaxIdleConns(n) }

func TestStoreExpiresIdleConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := openFreshTestStore(t)
		// Hold the full pool at once to simulate a burst returning it.
		const warm = 96
		func() {
			for range warm {
				conn, err := st.db.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := conn.Close(); err != nil {
						t.Error(err)
					}
				}()
			}
		}()

		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got := st.db.Stats(); got.OpenConnections != warm || got.Idle != warm {
			t.Fatalf("after 5s idle: open = %d, idle = %d, want %d of each", got.OpenConnections, got.Idle, warm)
		}

		// Allow the cleaner's next sweep after the one-minute expiry.
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := st.db.Stats(); got.OpenConnections != 0 || got.MaxIdleTimeClosed != warm {
			t.Fatalf("after expiry: open = %d, expired = %d, want 0 open and %d expired", got.OpenConnections, got.MaxIdleTimeClosed, warm)
		}
		if err := st.db.PingContext(t.Context()); err != nil {
			t.Fatalf("reopen after expiry: %v", err)
		}
	})
}
