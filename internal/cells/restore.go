package cells

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Row: community restore.
//
//	(1) restoring (the router refuses), with a journal row naming the
//	    snapshot;
//	(2) in one instance transaction: bump restore_generation (voiding every
//	    proof), set restore_generation_started_at to now (every instance
//	    credential issued before it is refused in X), and copy every revoked
//	    shadow of the outgoing file into SHADOW_REVOCATION;
//	(3) swap the file;
//	(4) revoke every shadow (terminal), bump every epoch, verify every link
//	    both ways (mismatches suspended);
//	(5) active.
//
// Slice 2 change: the design's step 2 reads the outgoing cell file inside the
// instance transaction, which the lock-order rule forbids. The spike stops
// the cell's jobs and reads the revoked shadows first (the community is
// already refusing requests from step 1), then runs the instance
// transaction. A shadow the cell revoked between the two would be caught by
// step 4, which makes every shadow of the restored file terminal, and by
// the issued-after rule, which refuses every pre-restore credential anyway.

// Snapshot writes a consistent copy of the cell's database to path (a
// backup, as `VACUUM INTO` makes one).
func (c *Cell) Snapshot(ctx context.Context, path string) error {
	if err := cellCallAllowed(ctx); err != nil {
		return err
	}
	if _, err := c.side.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return fmt.Errorf("cells: snapshot: %w", err)
	}
	return nil
}

// RestoreCommunity restores X from a snapshot file.
func (rt *Router) RestoreCommunity(ctx context.Context, communityID, snapshot string) error {
	if err := rt.instStep(ctx, "restore/1", func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE communities SET state = 'restoring' WHERE id = ? AND state = 'active'`, communityID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrBusy
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO community_ops (community_id, op, phase, arg, started_at) VALUES (?, 'restore', 1, ?, ?)`,
			communityID, snapshot, rt.inst.now().UnixMilli())
		return err
	}); err != nil {
		return err
	}
	return rt.resumeRestore(ctx, communityID, 1, snapshot)
}

// resumeRestore runs the restore row from the phase its journal records.
// Phase 1: nothing after step 1 committed. Phase 2: step 2 committed; steps
// 3 to 5 are idempotent and re-run whole.
func (rt *Router) resumeRestore(ctx context.Context, communityID string, phase int, snapshot string) error {
	cell := rt.cell(communityID)
	if cell == nil {
		return fmt.Errorf("cells: restore: no cell for %s", communityID)
	}
	cell.StopJobs()
	if phase < 2 {
		shadows, err := cell.Shadows(ctx)
		if err != nil {
			return err
		}
		if err := rt.instStep(ctx, "restore/2", func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx,
				`UPDATE communities SET restore_generation = restore_generation + 1, restore_generation_started_at = ? WHERE id = ?`,
				rt.inst.now().UnixMilli(), communityID); err != nil {
				return err
			}
			for _, sh := range shadows {
				if sh.Revoked {
					if err := rt.inst.recordShadowRevocation(ctx, tx, sh.InstanceCredentialID, communityID); err != nil {
						return err
					}
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE community_ops SET phase = 2 WHERE community_id = ?`, communityID); err != nil {
				return err
			}
			return rt.inst.audit(ctx, tx, communityID, "system", "community_restore_marked", "")
		}); err != nil {
			return err
		}
	}
	if err := rt.callStep("restore/3", func() error { return rt.swapCellFile(ctx, communityID, snapshot) }); err != nil {
		return err
	}
	cell = rt.cell(communityID)
	if cell == nil {
		return fmt.Errorf("cells: restore: cell %s did not reopen", communityID)
	}
	cell.StopJobs()
	// Step 4.
	shadows, err := cell.Shadows(ctx)
	if err != nil {
		return err
	}
	if err := rt.instStep(ctx, "restore/4", func(ctx context.Context, tx *sql.Tx) error {
		for _, sh := range shadows {
			if err := rt.inst.recordShadowRevocation(ctx, tx, sh.InstanceCredentialID, communityID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	rt.forgetCommunity(communityID)
	if err := rt.cellStep(ctx, cell, "restore/4.cell", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE credentials SET revoked_at = ? WHERE revoked_at IS NULL AND id IN (SELECT shadow_credential_id FROM instance_credential_ref)`,
			rt.inst.now().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO authority_epochs (principal_id, epoch) SELECT id, 1 FROM principals WHERE true
			 ON CONFLICT (principal_id) DO UPDATE SET epoch = epoch + 1`)
		return err
	}); err != nil {
		return err
	}
	if err := rt.callStep("restore/4.invalidate", func() error {
		_, err := cell.Store.InvalidateRestored(ctx, rt.inst.now())
		return err
	}); err != nil {
		return err
	}
	links, err := rt.inst.LinksOfCommunity(ctx, communityID)
	if err != nil {
		return err
	}
	var bad []Link
	for _, l := range links {
		if l.State != "live" {
			continue
		}
		ref, ok, err := cell.LinkRef(ctx, l.PrincipalID)
		if err != nil {
			return err
		}
		if !ok || !bytes.Equal(ref, l.Ref) {
			bad = append(bad, l)
		}
	}
	if err := rt.instStep(ctx, "restore/4.links", func(ctx context.Context, tx *sql.Tx) error {
		for _, l := range bad {
			if _, err := tx.ExecContext(ctx, `UPDATE membership_links SET state = 'suspended' WHERE account_id = ? AND community_id = ? AND state = 'live'`,
				l.AccountID, communityID); err != nil {
				return err
			}
			if err := rt.inst.audit(ctx, tx, communityID, "system", "link_suspended_mismatch", fmt.Sprintf("account:%d", l.AccountID)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	// Step 5.
	if err := rt.instStep(ctx, "restore/5", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE communities SET state = 'active' WHERE id = ? AND state = 'restoring'`, communityID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM community_ops WHERE community_id = ?`, communityID)
		return err
	}); err != nil {
		return err
	}
	cell.StartJobs()
	return nil
}

// swapCellFile replaces the cell's conch.db with the snapshot and reopens
// the cell. The old handles close first; the old WAL and shared-memory files
// go before the new file is renamed in, so no stale WAL is ever applied to
// the restored file. The copy is written beside the target and renamed, so
// the target is always either the old file or the whole snapshot.
func (rt *Router) swapCellFile(ctx context.Context, communityID, snapshot string) error {
	old := rt.removeCell(communityID)
	if old == nil {
		return fmt.Errorf("cells: swap: no cell for %s", communityID)
	}
	id, slug, dir := old.ID, old.Slug, old.Dir
	_ = old.Close()
	reopen := func() {
		if c, err := OpenCell(ctx, id, slug, dir); err == nil {
			rt.setCell(c)
		}
	}
	path := filepath.Join(dir, "conch.db")
	tmp := path + ".restore"
	if err := copyFile(snapshot, tmp); err != nil {
		reopen()
		return err
	}
	for _, sfx := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + sfx); err != nil && !errors.Is(err, os.ErrNotExist) {
			reopen()
			return fmt.Errorf("cells: swap: %w", err)
		}
	}
	// A kill here leaves the old file in place, with no WAL (the close
	// checkpointed it), and a stray copy the next swap overwrites.
	if err := rt.at("restore/3.rename"); err != nil {
		reopen()
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		reopen()
		return fmt.Errorf("cells: swap: %w", err)
	}
	c, err := OpenCell(ctx, id, slug, dir)
	if err != nil {
		return err
	}
	rt.setCell(c)
	return nil
}

func copyFile(src, dst string) (err error) {
	in, err := os.Open(src) // #nosec G304 -- a snapshot path the operator names
	if err != nil {
		return fmt.Errorf("cells: copy: %w", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) // #nosec G304 -- inside the cell's own directory
	if err != nil {
		return fmt.Errorf("cells: copy: %w", err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("cells: copy: %w", cerr)
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("cells: copy: %w", err)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("cells: copy: %w", err)
	}
	return nil
}

// forgetCommunity drops every cached bearer of a community.
func (rt *Router) forgetCommunity(communityID string) {
	rt.mu.Lock()
	for k := range rt.bearers {
		if k.community == communityID {
			delete(rt.bearers, k)
		}
	}
	rt.mu.Unlock()
}
