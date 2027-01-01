package server

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
	"modernc.org/sqlite"
)

const healthyTestBody = "{\"status\":\"ok\",\"version\":\"v1.2.3-test\",\"db\":\"ok\",\"voice\":\"not_configured\",\"download_page\":true}\n"

// fullDBControls holds only the databases a full-disk health test is driving.
// The one connection hook it installs does nothing for every other test.
var fullDBControls sync.Map // database path -> *fullDBControl

func init() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
		var hookErr error
		fullDBControls.Range(func(_, value any) bool {
			c := value.(*fullDBControl)
			if strings.HasPrefix(dsn, "file:"+c.path+"?") {
				hookErr = c.addConnection(conn)
				return false
			}
			return true
		})
		return hookErr
	})
}

type fullDBControl struct {
	path string

	mu          sync.Mutex
	connections []sqlite.ExecQuerierContext
	pageLimit   int
	probes      int
}

func (c *fullDBControl) addConnection(conn sqlite.ExecQuerierContext) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connections = append(c.connections, conn)
	if c.pageLimit > 0 {
		if _, err := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA max_page_count = %d", c.pageLimit), nil); err != nil {
			return err
		}
	}
	if hooks, ok := conn.(sqlite.HookRegisterer); ok {
		hooks.RegisterPreUpdateHook(func(data sqlite.SQLitePreUpdateData) {
			if data.DatabaseName != "main" || data.TableName != "server_settings" {
				return
			}
			values := make([]any, data.Count())
			if err := data.New(values...); err != nil || len(values) == 0 || values[0] != "healthz_write_probe" {
				return
			}
			c.mu.Lock()
			c.probes++
			c.mu.Unlock()
		})
	}
	return nil
}

func queryFullDB(conn sqlite.ExecQuerierContext, query string, columns int) ([]driver.Value, error) {
	rows, err := conn.QueryContext(context.Background(), query, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	values := make([]driver.Value, columns)
	if err := rows.Next(values); err != nil {
		return nil, err
	}
	return values, nil
}

func (c *fullDBControl) setPageLimit(t *testing.T, extraPages int) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.connections) == 0 {
		t.Fatal("the store has no connection to limit")
	}
	values, err := queryFullDB(c.connections[0], "PRAGMA page_count", 1)
	if err != nil {
		t.Fatal(err)
	}
	c.pageLimit = int(values[0].(int64)) + extraPages
	for _, conn := range c.connections {
		if _, err := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA max_page_count = %d", c.pageLimit), nil); err != nil {
			t.Fatal(err)
		}
	}
}

func (c *fullDBControl) probeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.probes
}

func (c *fullDBControl) tableCounts(t *testing.T) [4]int {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	values, err := queryFullDB(c.connections[0], `SELECT
		(SELECT count(*) FROM audit_events),
		(SELECT count(*) FROM messages),
		(SELECT count(*) FROM messages_fts_docsize),
		(SELECT count(*) FROM server_settings WHERE key = 'healthz_write_probe')`, 4)
	if err != nil {
		t.Fatal(err)
	}
	var out [4]int
	for i := range out {
		out[i] = int(values[i].(int64))
	}
	return out
}

func newFullHealthServer(t *testing.T) (*Server, *fullDBControl) {
	t.Helper()
	path := newTestDBPath(t)
	c := &fullDBControl{path: path}
	fullDBControls.Store(path, c)
	t.Cleanup(func() { fullDBControls.Delete(path) })
	st, err := store.OpenWithOptions(context.Background(), path, store.OpenOptions{MaxOpenConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	srv := New(Config{AuthMode: AuthOff, Listen: "127.0.0.1:0", Version: "v1.2.3-test"}, st)
	return srv, c
}

func requestHealth(srv *Server) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	return rec
}

func requireHealth(t *testing.T, rec *httptest.ResponseRecorder, code int, status string) {
	t.Helper()
	if rec.Code != code {
		t.Fatalf("healthz status = %d, want %d: %s", rec.Code, code, rec.Body)
	}
	h := decodeBody[schema.Health](t, rec)
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	want := "\"status\":\"" + status + "\",\"version\":\"v1.2.3-test\",\"db\":\"" + status + "\""
	if !strings.Contains(rec.Body.String(), want) {
		t.Errorf("healthz body = %s, want it to contain %s", rec.Body, want)
	}
	if strings.Contains(rec.Body.String(), "full") || strings.Contains(rec.Body.String(), "SQLITE") {
		t.Errorf("healthz exposes the database error: %s", rec.Body)
	}
}

func refuseOrdinaryWrite(t *testing.T, srv *Server) {
	t.Helper()
	if _, err := srv.store.AppendAuditEvent(context.Background(), "system", "full-disk-test", "", strings.Repeat("x", 16*1024)); err == nil || !strings.Contains(err.Error(), "database or disk is full") {
		t.Fatalf("write at the page limit = %v, want SQLITE_FULL", err)
	}
}

func TestHealthzFullDiskProbesAndRecovers(t *testing.T) {
	srv, db := newFullHealthServer(t)
	if rec := requestHealth(srv); rec.Code != http.StatusOK || rec.Body.String() != healthyTestBody {
		t.Fatalf("healthy healthz = %d %q, want 200 %q", rec.Code, rec.Body, healthyTestBody)
	}
	if got := db.probeCount(); got != 0 {
		t.Fatalf("a healthy server made %d write probes, want none", got)
	}
	before := db.tableCounts(t)
	logs := captureDiagLogs(t)
	db.setPageLimit(t, 0)
	refuseOrdinaryWrite(t, srv)
	refuseOrdinaryWrite(t, srv)

	var clock atomic.Int64
	start := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	clock.Store(start.UnixMilli())
	srv.now = func() time.Time { return time.UnixMilli(clock.Load()) }
	requireHealth(t, requestHealth(srv), http.StatusServiceUnavailable, schema.HealthDegraded)
	if got := db.probeCount(); got != 1 {
		t.Fatalf("first degraded healthz made %d probes, want 1", got)
	}
	var requests sync.WaitGroup
	for range 20 {
		requests.Go(func() {
			requireHealth(t, requestHealth(srv), http.StatusServiceUnavailable, schema.HealthDegraded)
		})
	}
	requests.Wait()
	if got := db.probeCount(); got != 1 {
		t.Fatalf("concurrent requests inside 30 seconds made %d probes, want 1", got)
	}
	clock.Store(start.Add(29 * time.Second).UnixMilli())
	requireHealth(t, requestHealth(srv), http.StatusServiceUnavailable, schema.HealthDegraded)
	if got := db.probeCount(); got != 1 {
		t.Fatalf("a request before 30 seconds made another probe: %d", got)
	}
	clock.Store(start.Add(30 * time.Second).UnixMilli())
	requireHealth(t, requestHealth(srv), http.StatusServiceUnavailable, schema.HealthDegraded)
	if got := db.probeCount(); got != 2 {
		t.Fatalf("the still-full store had %d probes after 30 seconds, want 2", got)
	}

	db.setPageLimit(t, 100)
	clock.Store(start.Add(time.Minute).UnixMilli())
	requireHealth(t, requestHealth(srv), http.StatusOK, schema.HealthOK)
	if got := db.probeCount(); got != 3 {
		t.Fatalf("recovery without an ordinary write made %d probes, want 3", got)
	}
	if rec := requestHealth(srv); rec.Code != http.StatusOK || rec.Body.String() != healthyTestBody {
		t.Errorf("recovered healthz = %d %q, want the original healthy answer", rec.Code, rec.Body)
	}
	if got := db.probeCount(); got != 3 {
		t.Errorf("a healthy server kept probing: %d probes", got)
	}
	if after := db.tableCounts(t); after != before {
		t.Errorf("the probes changed table contents: before %v, after %v", before, after)
	}
	if got := len(logs.lines("store: database writes need space")); got != 1 {
		t.Errorf("full-disk start log lines = %d, want 1:\n%s", got, logs.String())
	}
	if got := len(logs.lines("store: database writes have space again")); got != 1 {
		t.Errorf("full-disk recovery log lines = %d, want 1:\n%s", got, logs.String())
	}
	if !strings.Contains(logs.String(), "database or disk is full") {
		t.Errorf("the full-disk log does not name the reason:\n%s", logs.String())
	}
}

func TestHealthzFullDiskRecoversAfterOrdinaryWrite(t *testing.T) {
	srv, db := newFullHealthServer(t)
	logs := captureDiagLogs(t)
	db.setPageLimit(t, 0)
	refuseOrdinaryWrite(t, srv)
	requireHealth(t, requestHealth(srv), http.StatusServiceUnavailable, schema.HealthDegraded)
	if got := db.probeCount(); got != 1 {
		t.Fatalf("probes = %d, want 1", got)
	}
	db.setPageLimit(t, 100)
	if _, err := srv.store.AppendAuditEvent(context.Background(), "system", "space-freed", "", ""); err != nil {
		t.Fatalf("ordinary write after space was freed: %v", err)
	}
	requireHealth(t, requestHealth(srv), http.StatusOK, schema.HealthOK)
	if got := db.probeCount(); got != 1 {
		t.Errorf("the successful ordinary write did not replace a health probe: %d probes", got)
	}
	if got := len(logs.lines("store: database writes need space")); got != 1 {
		t.Errorf("full-disk start log lines = %d, want 1", got)
	}
	if got := len(logs.lines("store: database writes have space again")); got != 1 {
		t.Errorf("full-disk recovery log lines = %d, want 1", got)
	}
}

// TestHealthzDoesNotWaitForABusyDatabase: another program that holds the
// database's write lock delays the test write, not the answer.
func TestHealthzDoesNotWaitForABusyDatabase(t *testing.T) {
	srv, db := newFullHealthServer(t)
	db.setPageLimit(t, 0)
	refuseOrdinaryWrite(t, srv)
	db.setPageLimit(t, 100)
	other, err := sql.Open("sqlite", db.path)
	if err != nil {
		t.Fatal(err)
	}
	other.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = other.Close() })
	if _, err := other.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	asked := time.Now()
	requireHealth(t, requestHealth(srv), http.StatusServiceUnavailable, schema.HealthDegraded)
	if took := time.Since(asked); took > 3500*time.Millisecond {
		t.Errorf("healthz took %v beside a held write lock", took)
	}
	if _, err := other.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	// The write that was waiting goes through and ends the state by itself.
	deadline := time.Now().Add(10 * time.Second)
	for srv.store.WritesFull() {
		if time.Now().After(deadline) {
			t.Fatal("the waiting test write never ended the full state")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
