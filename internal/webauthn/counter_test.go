package webauthn

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	_ "modernc.org/sqlite" // the driver conchd uses; the test's passkeys table
)

// The guarded-write contract (design §8.3, PK1 signCount rows): the package
// checks the counter rule against the stored value it is given, and the
// caller makes CounterUpdate's write, guarded on that same stored value, in
// the transaction that mints. PK3 and PK4 repeat these against the real
// store.

func openCounterDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "counter.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE passkeys (
		id INTEGER PRIMARY KEY,
		credential_id BLOB NOT NULL UNIQUE,
		public_key BLOB NOT NULL,
		sign_count INTEGER NOT NULL,
		backup_eligible INTEGER NOT NULL,
		user_handle BLOB NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func storePasskey(t *testing.T, db *sql.DB, a *softAuth, count uint32) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO passkeys (id, credential_id, public_key, sign_count, backup_eligible, user_handle)
		VALUES (1, ?, ?, ?, 0, ?)`, a.credID, a.cose(), count, a.userHandle); err != nil {
		t.Fatal(err)
	}
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readPasskey(ctx context.Context, q querier, credID []byte) (Credential, bool) {
	var cred Credential
	var count int64
	err := q.QueryRowContext(ctx, `SELECT credential_id, public_key, sign_count, backup_eligible, user_handle
		FROM passkeys WHERE credential_id = ?`, credID).Scan(&cred.ID, &cred.PublicKey, &count, &cred.BackupEligible, &cred.UserHandle)
	if err != nil {
		return Credential{}, false
	}
	cred.SignCount = uint32(count) //nolint:gosec // the test stores uint32 values only
	return cred, true
}

func storedCount(t *testing.T, db *sql.DB) uint32 {
	t.Helper()
	var n int64
	if err := db.QueryRow(`SELECT sign_count FROM passkeys WHERE id = 1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return uint32(n) //nolint:gosec // the test stores uint32 values only
}

// mint runs one finish as PK4 will: in one IMMEDIATE transaction, read the
// row, verify, make the guarded write, commit. It reports whether it
// minted; a refusal rolls back.
func mint(ctx context.Context, db *sql.DB, c *Ceremonies, ch Challenge, resp AssertionResponse) (minted bool, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return false, err
	}
	defer func() {
		end := "ROLLBACK"
		if minted {
			end = "COMMIT"
		}
		if _, cerr := conn.ExecContext(ctx, end); cerr != nil && err == nil {
			minted, err = false, cerr
		}
	}()
	as, ferr := c.FinishAssertion(ch.ID, PurposeReauth, subject, resp, func(id []byte) (Credential, bool) {
		return readPasskey(ctx, conn, id)
	})
	if ferr != nil {
		return false, nil
	}
	if from, to, write := as.CounterUpdate(); write {
		res, err := conn.ExecContext(ctx, `UPDATE passkeys SET sign_count = ? WHERE id = 1 AND sign_count = ?`, to, from)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return false, err // another assertion moved the counter first
		}
	}
	return true, nil
}

func TestCounterStoredValue(t *testing.T) {
	tests := []struct {
		name        string
		stored, got uint32
		wantMint    bool
		wantStored  uint32
	}{
		{"0, 0 accepted, nothing written", 0, 0, true, 0},
		{"0, n accepted and stored", 0, 9, true, 9},
		{"n, n refused, unchanged", 9, 9, false, 9},
		{"n, n-1 refused, unchanged", 9, 8, false, 9},
		{"n, 0 refused, unchanged", 9, 0, false, 9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			db := openCounterDB(t)
			a := newSoftAuth(t, ES256)
			storePasskey(t, db, a, tt.stored)
			c, _ := newTestCeremonies(t)
			ch := beginGet(t, c, a, PurposeReauth, false)
			minted, err := mint(ctx, db, c, ch, a.assertion(ch, flagUP, tt.got))
			if err != nil {
				t.Fatal(err)
			}
			if minted != tt.wantMint {
				t.Fatalf("minted %v, want %v", minted, tt.wantMint)
			}
			if got := storedCount(t, db); got != tt.wantStored {
				t.Fatalf("stored count %d, want %d", got, tt.wantStored)
			}
		})
	}
}

// TestCounterRace: two assertions at one count, each verified against the
// same stored value before either writes. The guarded write lets exactly
// one mint. Run under -race.
func TestCounterRace(t *testing.T) {
	ctx := t.Context()
	db := openCounterDB(t)
	a := newSoftAuth(t, EdDSA)
	storePasskey(t, db, a, 3)
	c, _ := newTestCeremonies(t)

	const n = 2
	var chs [n]Challenge
	var resps [n]AssertionResponse
	for i := range n {
		chs[i] = beginGet(t, c, a, PurposeReauth, false)
		resps[i] = a.assertion(chs[i], flagUP, 4) // the same count twice: a cloned key
	}
	// Both read the row (stored 3) and verify before either writes.
	stored, ok := readPasskey(ctx, db, a.credID)
	if !ok {
		t.Fatal("no row")
	}
	var verified [n]*Assertion
	for i := range n {
		as, err := c.FinishAssertion(chs[i].ID, PurposeReauth, subject, resps[i], func([]byte) (Credential, bool) { return stored, true })
		if err != nil {
			t.Fatalf("assertion %d refused by %q", i, checkOf(err))
		}
		verified[i] = as
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := range n {
		wg.Go(func() {
			from, to, write := verified[i].CounterUpdate()
			if !write {
				t.Error("no write for a moving counter")
				return
			}
			res, err := db.ExecContext(ctx, `UPDATE passkeys SET sign_count = ? WHERE id = 1 AND sign_count = ?`, to, from)
			if err != nil {
				t.Error(err)
				return
			}
			if n, _ := res.RowsAffected(); n == 1 {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d guarded writes succeeded, want exactly 1", wins)
	}
	if got := storedCount(t, db); got != 4 {
		t.Fatalf("stored count %d, want 4", got)
	}

	// And through whole minting transactions, racing: at most one of two
	// fresh assertions at one count mints.
	var minted [n]bool
	for i := range n {
		chs[i] = beginGet(t, c, a, PurposeReauth, false)
		resps[i] = a.assertion(chs[i], flagUP, 5)
	}
	for i := range n {
		wg.Go(func() {
			ok, err := mint(ctx, db, c, chs[i], resps[i])
			if err != nil {
				t.Error(err)
			}
			minted[i] = ok
		})
	}
	wg.Wait()
	if minted[0] == minted[1] {
		t.Fatalf("minted %v: want exactly one", minted)
	}
	if got := storedCount(t, db); got != 5 {
		t.Fatalf("stored count %d, want 5", got)
	}
}
