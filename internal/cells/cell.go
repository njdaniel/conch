package cells

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
)

// cellSideSchema is the identity side tables a community database gains
// (04 §4.2). They live in the cell's own conch.db, beside today's schema, so
// a backup or export of the community carries them.
const cellSideSchema = `
CREATE TABLE IF NOT EXISTS instance_link (
	principal_id INTEGER PRIMARY KEY REFERENCES principals(id),
	link_ref BLOB NOT NULL UNIQUE
);
CREATE TABLE IF NOT EXISTS instance_credential_ref (
	shadow_credential_id INTEGER PRIMARY KEY REFERENCES credentials(id),
	instance_credential_id INTEGER NOT NULL UNIQUE
);
CREATE TABLE IF NOT EXISTS authority_epochs (
	principal_id INTEGER PRIMARY KEY REFERENCES principals(id),
	epoch INTEGER NOT NULL DEFAULT 0
);
-- The join ticket the cell commits with the principal (§4.5 join row, step 2),
-- so the repair pass can ask which principal holds a pending ticket.
CREATE TABLE IF NOT EXISTS instance_join_ticket (
	ticket BLOB PRIMARY KEY,
	principal_id INTEGER NOT NULL UNIQUE REFERENCES principals(id)
);
-- The role-change row commits the epoch bump in the same transaction as the
-- role (§4.5). today's SetRole is one store transaction, so the spike bumps
-- the epoch with a trigger rather than change the store; P3 moves it into
-- setRoleTx.
CREATE TRIGGER IF NOT EXISTS authority_epoch_on_role AFTER UPDATE OF role, owner ON principals
WHEN OLD.role IS NOT NEW.role OR OLD.owner IS NOT NEW.owner
BEGIN
	INSERT INTO authority_epochs (principal_id, epoch) VALUES (NEW.id, 1)
	ON CONFLICT (principal_id) DO UPDATE SET epoch = epoch + 1;
END;
`

// Cell is one community: its own conch.db (today's schema plus the side
// tables), its own files directory, and an unmodified internal/server.Server
// over them. Nothing in a cell knows another cell exists.
type Cell struct {
	ID   string
	Slug string
	Dir  string
	// Store is today's store over the cell's database.
	Store *store.Store
	// side is a second pool over the same file, for the side tables and the
	// shadow rows the store has no method for.
	side *sql.DB
	srv  *server.Server

	// jobs stands for the cell's background jobs and timers (the push
	// sender, the voice poller, sweepers). The spike never starts the real
	// ones; the suspend and restore rows stop and start this flag, and the
	// tests read it.
	jobsMu sync.Mutex
	jobs   bool
}

// StartJobs starts the cell's background jobs. The router does it only for
// an active community, after the start-up repair pass.
func (c *Cell) StartJobs() { c.jobsMu.Lock(); c.jobs = true; c.jobsMu.Unlock() }

// StopJobs stops them. It is idempotent.
func (c *Cell) StopJobs() { c.jobsMu.Lock(); c.jobs = false; c.jobsMu.Unlock() }

// JobsRunning reports whether the cell's jobs run.
func (c *Cell) JobsRunning() bool { c.jobsMu.Lock(); defer c.jobsMu.Unlock(); return c.jobs }

// OpenCell opens (creating if necessary) the cell rooted at dir.
func OpenCell(ctx context.Context, id, slug, dir string) (*Cell, error) {
	return OpenCellConfig(ctx, id, slug, dir, nil)
}

// OpenCellConfig is OpenCell with a hook that may change the cell's
// server.Config before the server is built. The benchmark harness
// (e2e/bench, issue #3206) uses it to give every cell the same LiveKit and
// upload settings a standalone conchd gets; tweak nil is OpenCell.
func OpenCellConfig(ctx context.Context, id, slug, dir string, tweak func(*server.Config)) (*Cell, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("cells: cell dir: %w", err)
	}
	path := filepath.Join(dir, "conch.db")
	st, err := store.Open(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("cells: open cell %s: %w", slug, err)
	}
	side, err := sql.Open("sqlite", sqliteDSN(path, true))
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("cells: open cell side %s: %w", slug, err)
	}
	if _, err := side.ExecContext(ctx, cellSideSchema); err != nil {
		_ = side.Close()
		_ = st.Close()
		return nil, fmt.Errorf("cells: cell side schema: %w", err)
	}
	cfg := server.Config{
		AuthMode:       server.AuthRequired,
		DataDir:        dir,
		Listen:         "127.0.0.1:0",
		Version:        "spike",
		ServerName:     slug,
		MaxUploadBytes: 1 << 20,
	}
	if tweak != nil {
		tweak(&cfg)
	}
	srv := server.New(cfg, st)
	return &Cell{ID: id, Slug: slug, Dir: dir, Store: st, side: side, srv: srv}, nil
}

// Close closes the cell's databases.
func (c *Cell) Close() error {
	return errors.Join(c.side.Close(), c.Store.Close())
}

// Handler is the cell's unmodified HTTP handler.
func (c *Cell) Handler() http.Handler { return c.srv.Handler() }

// Serve runs the cell's server until ctx ends: its real background jobs
// (sweepers, approval timers, the voice poller when voice is configured)
// and a listener on Config.Listen that nothing uses, since requests reach
// the cell through Handler. The spike's tests never call it; the benchmark
// harness does, so a cell costs what a standalone conchd's jobs cost.
func (c *Cell) Serve(ctx context.Context) error { return c.srv.Serve(ctx) }

// SetLinkRef writes the cell's half of a pairwise link.
func (c *Cell) SetLinkRef(ctx context.Context, principalID int64, ref []byte) error {
	if err := cellCallAllowed(ctx); err != nil {
		return err
	}
	_, err := c.side.ExecContext(ctx,
		`INSERT INTO instance_link (principal_id, link_ref) VALUES (?, ?)
		 ON CONFLICT (principal_id) DO UPDATE SET link_ref = excluded.link_ref`, principalID, ref)
	if err != nil {
		return fmt.Errorf("cells: set link ref: %w", err)
	}
	return nil
}

// LinkRef returns the cell's half of a principal's link.
func (c *Cell) LinkRef(ctx context.Context, principalID int64) ([]byte, bool, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return nil, false, err
	}
	var ref []byte
	err := c.side.QueryRowContext(ctx, `SELECT link_ref FROM instance_link WHERE principal_id = ?`, principalID).Scan(&ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cells: link ref: %w", err)
	}
	return ref, true, nil
}

// Shadow is a cell's view of one shadow credential row.
type Shadow struct {
	ID                   int64
	InstanceCredentialID int64
	PrincipalID          int64
	Revoked              bool
}

// ShadowFor finds the shadow of an instance credential in this cell.
func (c *Cell) ShadowFor(ctx context.Context, instanceCredentialID int64) (Shadow, bool, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return Shadow{}, false, err
	}
	s := Shadow{InstanceCredentialID: instanceCredentialID}
	var revoked sql.NullInt64
	err := c.side.QueryRowContext(ctx,
		`SELECT cr.id, cr.principal_id, cr.revoked_at FROM instance_credential_ref r
		 JOIN credentials cr ON cr.id = r.shadow_credential_id
		 WHERE r.instance_credential_id = ?`, instanceCredentialID).Scan(&s.ID, &s.PrincipalID, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return Shadow{}, false, nil
	}
	if err != nil {
		return Shadow{}, false, fmt.Errorf("cells: shadow: %w", err)
	}
	s.Revoked = revoked.Valid
	return s, true, nil
}

// Shadows lists every shadow in the cell, for the repair pass.
func (c *Cell) Shadows(ctx context.Context) ([]Shadow, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return nil, err
	}
	rows, err := c.side.QueryContext(ctx,
		`SELECT cr.id, r.instance_credential_id, cr.principal_id, cr.revoked_at FROM instance_credential_ref r
		 JOIN credentials cr ON cr.id = r.shadow_credential_id ORDER BY cr.id`)
	if err != nil {
		return nil, fmt.Errorf("cells: shadows: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Shadow
	for rows.Next() {
		var s Shadow
		var revoked sql.NullInt64
		if err := rows.Scan(&s.ID, &s.InstanceCredentialID, &s.PrincipalID, &revoked); err != nil {
			return nil, fmt.Errorf("cells: shadows: %w", err)
		}
		s.Revoked = revoked.Valid
		out = append(out, s)
	}
	return out, rows.Err()
}

// MintShadow creates the shadow of an instance credential for principalID,
// with its ref, in one cell transaction. The shadow mirrors what the cell's
// own queries read off a credential row: expiry (liveCredentialWhere,
// invalidVoiceRooms), the principal's generation (currentAuthSQL) and
// self_made (the DM and call routes, #2042). Its token_hash is the hash of a
// token nobody holds; RekeyShadow replaces it with one only the router holds.
//
// This is a store path approach (a) adds: in P3 it moves into store.
func (c *Cell) MintShadow(ctx context.Context, instanceCredentialID, principalID int64, expiresAt *time.Time) (Shadow, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return Shadow{}, err
	}
	tok, err := newToken()
	if err != nil {
		return Shadow{}, err
	}
	var exp any
	if expiresAt != nil {
		exp = expiresAt.UnixMilli()
	}
	tx, err := c.side.BeginTx(ctx, nil)
	if err != nil {
		return Shadow{}, fmt.Errorf("cells: mint shadow: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO credentials (principal_id, label, token_hash, created_at, expires_at, auth_generation, self_made)
		 SELECT id, 'shadow', ?, ?, ?, auth_generation, 1 FROM principals WHERE id = ? AND disabled_at IS NULL`,
		hashToken(tok), time.Now().UnixMilli(), exp, principalID)
	if err != nil {
		return Shadow{}, fmt.Errorf("cells: mint shadow: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Shadow{}, store.ErrPrincipalNotFound
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Shadow{}, fmt.Errorf("cells: mint shadow: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO instance_credential_ref (shadow_credential_id, instance_credential_id) VALUES (?, ?)`,
		id, instanceCredentialID); err != nil {
		return Shadow{}, fmt.Errorf("cells: mint shadow ref: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Shadow{}, fmt.Errorf("cells: mint shadow: %w", err)
	}
	return Shadow{ID: id, InstanceCredentialID: instanceCredentialID, PrincipalID: principalID}, nil
}

// RekeyShadow gives a live shadow a fresh bearer and returns it. The bearer
// lives only in the router's memory and goes only to this cell's handler; a
// restarted router rekeys on first use. It refuses a revoked shadow.
func (c *Cell) RekeyShadow(ctx context.Context, shadowID int64) (string, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return "", err
	}
	tok, err := newToken()
	if err != nil {
		return "", err
	}
	res, err := c.side.ExecContext(ctx,
		`UPDATE credentials SET token_hash = ? WHERE id = ? AND revoked_at IS NULL`, hashToken(tok), shadowID)
	if err != nil {
		return "", fmt.Errorf("cells: rekey shadow: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", ErrInvalid
	}
	return tok, nil
}

// RevokeShadow revokes a shadow through today's store path, so its sessions,
// push registrations and voice holders end exactly as a revoked credential's
// do today.
//
// Today's path refuses to revoke the last live credential of an owner
// (ErrLastOperator), because in single mode that owner could not sign in
// again. In a cell that guard is wrong: the owner's password and TOTP live
// in instance.db, the cell never counts them, and the instance credential is
// already dead. RevokeShadow then falls back to a direct revoke, which skips
// the session, push and call endings revokeCredential does in the same
// transaction (their own liveness joins refuse the dead row; the sweeps end
// them). In P3 this is a guard-free "revoke shadow" store path: one of the
// store changes approach (a) cannot avoid.
func (c *Cell) RevokeShadow(ctx context.Context, shadowID int64) error {
	if err := cellCallAllowed(ctx); err != nil {
		return err
	}
	err := c.Store.RevokeCredential(ctx, "system", shadowID)
	switch {
	case errors.Is(err, store.ErrCredentialNotFound):
		return nil
	case errors.Is(err, store.ErrLastOperator):
		_, err = c.side.ExecContext(ctx, `UPDATE credentials SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
			time.Now().UnixMilli(), shadowID)
		if err != nil {
			return fmt.Errorf("cells: revoke owner shadow: %w", err)
		}
		return nil
	}
	return err
}

// ErrLastOwner refuses to disable the last owner of a community able to
// sign in.
var ErrLastOwner = errors.New("cells: last owner able to sign in")

// DisableGuarded disables a principal under an owner guard that counts from
// the instance: the other enabled owners whose link is live and whose
// account can sign in. It is the fix slice 1 found the owner count needs
// (the cell's own guard counts credentials and passwords that now live in
// instance.db), and the case the lock-order rule was written for: a cell
// transaction that reads instance.db. between, if set, runs inside the
// transaction after the count (tests use it to interleave).
func (c *Cell) DisableGuarded(ctx context.Context, in *Instance, principalID int64, between func()) error {
	return c.tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var owner int
		err := tx.QueryRowContext(ctx, `SELECT owner FROM principals WHERE id = ? AND disabled_at IS NULL`, principalID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cells: guarded disable: %w", err)
		}
		if owner == 1 {
			rows, err := tx.QueryContext(ctx,
				`SELECT l.link_ref FROM principals p JOIN instance_link l ON l.principal_id = p.id
				 WHERE p.owner = 1 AND p.disabled_at IS NULL AND p.id != ?`, principalID)
			if err != nil {
				return fmt.Errorf("cells: guarded disable: %w", err)
			}
			var refs [][]byte
			for rows.Next() {
				var ref []byte
				if err := rows.Scan(&ref); err != nil {
					_ = rows.Close()
					return err
				}
				refs = append(refs, ref)
			}
			_ = rows.Close()
			able := 0
			for _, ref := range refs {
				ok, err := in.ownerAbleToSignIn(ctx, c.ID, ref)
				if err != nil {
					return err
				}
				if ok {
					able++
				}
			}
			if between != nil {
				between()
			}
			if able == 0 {
				return ErrLastOwner
			}
		}
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE principals SET disabled_at = ? WHERE id = ?`, now, principalID); err != nil {
			return fmt.Errorf("cells: guarded disable: %w", err)
		}
		_, err = tx.ExecContext(ctx, `UPDATE credentials SET revoked_at = ? WHERE principal_id = ? AND revoked_at IS NULL`, now, principalID)
		return err
	})
}
