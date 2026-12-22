package cells

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Rewrite is approach (b) on the slice: the cell keeps no credential rows
// for instance credentials. Its community tables hold instance credential
// ids directly, and every liveness question the store answers today with a
// join on credentials becomes a call to instance.db.
//
// Each method here is the rewritten form of a store path the census lists.
// The pool runs with foreign_keys off: it stands in for the table rebuilds
// (b) needs, because ten tables declare REFERENCES credentials(id) and an
// instance id is no row of the cell's credentials table.
type Rewrite struct {
	cell *Cell
	inst *Instance
	db   *sql.DB
}

// NewRewrite opens approach (b) over a cell.
func NewRewrite(_ context.Context, cell *Cell, inst *Instance) (*Rewrite, error) {
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(cell.Dir, "conch.db"), false))
	if err != nil {
		return nil, fmt.Errorf("cells: rewrite pool: %w", err)
	}
	return &Rewrite{cell: cell, inst: inst, db: db}, nil
}

// Close closes the pool.
func (rw *Rewrite) Close() error { return rw.db.Close() }

// live asks instance.db whether credentialID may act in this cell as
// principalID: the instance credential is live, its audience fits, the pair
// is not terminal, and the account's link names principalID.
func (rw *Rewrite) live(ctx context.Context, credentialID, principalID int64) (bool, error) {
	c, err := rw.inst.CredentialByID(ctx, credentialID)
	if errors.Is(err, ErrInvalid) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ok, err := rw.inst.CredentialLiveIn(ctx, credentialID, rw.cell.ID)
	if err != nil || !ok {
		return false, err
	}
	l, found, err := rw.inst.LinkOf(ctx, c.AccountID, rw.cell.ID)
	if err != nil || !found {
		return false, err
	}
	return l.State == "live" && l.PrincipalID == principalID, nil
}

// CreateSession is store.CreateSession rewritten: the credential check moves
// out of the cell's transaction into an instance read before it. The two
// are no longer atomic: a revoke that commits on the instance between the
// read and the insert leaves a session for a dead credential until a sweep
// finds it (TestRewriteCheckThenWriteGap).
func (rw *Rewrite) CreateSession(ctx context.Context, credentialID, principalID int64, client string, between func()) (int64, error) {
	ok, err := rw.live(ctx, credentialID, principalID)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, ErrInvalid
	}
	if between != nil {
		between()
	}
	now := time.Now().UnixMilli()
	res, err := rw.db.ExecContext(ctx,
		`INSERT INTO sessions (principal_id, credential_id, client, started_at, last_seen_at, state)
		 SELECT id, ?, ?, ?, ?, 'online' FROM principals WHERE id = ? AND disabled_at IS NULL`,
		credentialID, client, now, now, principalID)
	if err != nil {
		return 0, fmt.Errorf("cells: rewrite create session: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, ErrInvalid
	}
	return res.LastInsertId()
}

// SweepDeadSessions is the half of store.SweepSessions that ends sessions
// whose credential is dead, rewritten: list the live sessions' credential
// ids, ask the instance about each, end the dead ones.
func (rw *Rewrite) SweepDeadSessions(ctx context.Context) (int, error) {
	type row struct{ id, cred, principal int64 }
	rows, err := rw.db.QueryContext(ctx, `SELECT id, credential_id, principal_id FROM sessions WHERE ended_at IS NULL`)
	if err != nil {
		return 0, fmt.Errorf("cells: rewrite sweep: %w", err)
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.cred, &r.principal); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("cells: rewrite sweep: %w", err)
		}
		all = append(all, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	ended := 0
	for _, r := range all {
		ok, err := rw.live(ctx, r.cred, r.principal)
		if err != nil {
			return ended, err
		}
		if ok {
			continue
		}
		now := time.Now().UnixMilli()
		if _, err := rw.db.ExecContext(ctx,
			`UPDATE sessions SET ended_at = ?, state = 'offline' WHERE id = ? AND ended_at IS NULL`, now, r.id); err != nil {
			return ended, fmt.Errorf("cells: rewrite sweep: %w", err)
		}
		ended++
	}
	return ended, nil
}

// SessionLive reports whether a session is still open.
func (rw *Rewrite) SessionLive(ctx context.Context, id int64) (bool, error) {
	var ended sql.NullInt64
	if err := rw.db.QueryRowContext(ctx, `SELECT ended_at FROM sessions WHERE id = ?`, id).Scan(&ended); err != nil {
		return false, fmt.Errorf("cells: rewrite session: %w", err)
	}
	return !ended.Valid, nil
}

// CreatePushRegistration is store.CreatePushRegistration rewritten. The
// principal comes from the instance link, not from a join on the cell's
// credentials table, and the per-principal cap must count only
// registrations whose credentials the instance still calls live.
func (rw *Rewrite) CreatePushRegistration(ctx context.Context, credentialID, principalID int64, app, endpoint string) (string, error) {
	ok, err := rw.live(ctx, credentialID, principalID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrInvalid
	}
	raw := make([]byte, schema.PushRegistrationIDBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("cells: rewrite push id: %w", err)
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	now := time.Now().UnixMilli()
	_, err = rw.db.ExecContext(ctx,
		`INSERT INTO push_registrations (id, credential_id, principal_id, transport, platform, app, endpoint,
		     target_fingerprint, created_at, updated_at, state)
		 VALUES (?, ?, ?, 'webpush', 'web', ?, ?, ?, ?, ?, 'active')`,
		id, credentialID, principalID, app, endpoint, "fp-"+id, now, now)
	if err != nil {
		return "", fmt.Errorf("cells: rewrite create push: %w", err)
	}
	return id, nil
}

// PushRegistrationLive is store.PushRegistrationLive rewritten: read the
// registration in the cell, then ask the instance about its credential. The
// push sender asks this before every wake.
func (rw *Rewrite) PushRegistrationLive(ctx context.Context, id string) (bool, error) {
	var cred, principal int64
	err := rw.db.QueryRowContext(ctx,
		`SELECT credential_id, principal_id FROM push_registrations WHERE id = ? AND state = 'active'`, id).Scan(&cred, &principal)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cells: rewrite push live: %w", err)
	}
	return rw.live(ctx, cred, principal)
}

// RecordVoiceHolder is store.RecordVoiceHolder: key-only, so its SQL is
// unchanged. Only the foreign key is in the way.
func (rw *Rewrite) RecordVoiceHolder(ctx context.Context, roomID, principalID, credentialID int64) error {
	_, err := rw.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO voice_room_holders (room_id, principal_id, credential_id, created_at) VALUES (?, ?, ?, ?)`,
		roomID, principalID, credentialID, time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("cells: rewrite voice holder: %w", err)
	}
	return nil
}

// RoomHasInvalidHolder is the credential half of store.invalidVoiceRooms
// rewritten: one instance question per holder.
func (rw *Rewrite) RoomHasInvalidHolder(ctx context.Context, roomID int64) (bool, error) {
	rows, err := rw.db.QueryContext(ctx, `SELECT principal_id, credential_id FROM voice_room_holders WHERE room_id = ?`, roomID)
	if err != nil {
		return false, fmt.Errorf("cells: rewrite holders: %w", err)
	}
	type h struct{ p, c int64 }
	var hs []h
	for rows.Next() {
		var x h
		if err := rows.Scan(&x.p, &x.c); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("cells: rewrite holders: %w", err)
		}
		hs = append(hs, x)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	for _, x := range hs {
		ok, err := rw.live(ctx, x.c, x.p)
		if err != nil {
			return false, err
		}
		if !ok {
			return true, nil
		}
	}
	return false, nil
}

// OwnersAbleToSignIn is liveOperatorCredentialsTx rewritten: owners are in
// the cell, links and credentials in the instance. It cannot run inside the
// cell's write transaction that disables or demotes, so the guard and the
// write are no longer atomic.
func (rw *Rewrite) OwnersAbleToSignIn(ctx context.Context, exceptPrincipalID int64) (int, error) {
	rows, err := rw.db.QueryContext(ctx,
		`SELECT id FROM principals WHERE role = 'operator' AND owner = 1 AND disabled_at IS NULL AND id <> ?`, exceptPrincipalID)
	if err != nil {
		return 0, fmt.Errorf("cells: rewrite owners: %w", err)
	}
	owners := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("cells: rewrite owners: %w", err)
		}
		owners[id] = true
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	links, err := rw.inst.LinksOfCommunity(ctx, rw.cell.ID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, l := range links {
		if l.State != "live" || !owners[l.PrincipalID] {
			continue
		}
		ids, err := rw.inst.LiveCredentialIDs(ctx, l.AccountID, rw.cell.ID)
		if err != nil {
			return 0, err
		}
		if len(ids) > 0 {
			n++
		}
	}
	return n, nil
}
