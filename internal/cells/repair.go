package cells

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RepairInterval is how often a running router repeats the repair pass. It
// is the stated bound on the fan-out window (slice 2, item 8): after an
// instance-side revoke whose synchronous fan-out failed, a cell's background
// jobs can see the revoked shadow as live for at most one RepairInterval
// plus one pass. After a fan-out that succeeded the window is the time
// between the instance commit and the cell commit, inside one request. At
// start the pass runs before any cell's jobs start (Router.Start).
const RepairInterval = 30 * time.Second

// Repair runs one runtime repair pass.
func (rt *Router) Repair(ctx context.Context) error {
	_, err := rt.RepairPass(ctx, false)
	return err
}

// RepairPass is the §4.5 repair pass over every row. It returns how many
// actions it took; a converged state takes none. atStart is the pass a
// (re)started router runs before it serves: nothing is in flight, so a
// first write with nothing after it is abandoned at once rather than after
// repairGrace. Repair never mints a shadow, never un-revokes, never rebinds
// a link and never widens access, except to finish a grant whose own proof
// is already committed (a join the cell committed, a proved claim).
func (rt *Router) RepairPass(ctx context.Context, atStart bool) (int, error) {
	total := 0
	var errs []error
	for _, phase := range []func(context.Context, bool) (int, error){
		rt.repairCommunityOps,
		rt.repairAccountDeletes,
		rt.repairRemovals,
		rt.repairJoins,
		rt.repairClaims,
		rt.repairBreakGlass,
		rt.repairCodes,
		rt.repairLinks,
		rt.repairShadows,
	} {
		n, err := phase(ctx, atStart)
		total += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return total, errors.Join(errs...)
}

// RunRepairLoop repeats the pass on every tick until ctx ends, and reports
// each pass's action count on passes (if not nil).
func (rt *Router) RunRepairLoop(ctx context.Context, tick <-chan time.Time, passes chan<- int) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			n, _ := rt.RepairPass(ctx, false)
			if passes != nil {
				select {
				case passes <- n:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func (rt *Router) graceOver(atStart bool, createdMillis int64) bool {
	return atStart || rt.inst.now().Add(-repairGrace).UnixMilli() >= createdMillis
}

// Community suspend, delete and restore: resume from the journal.
func (rt *Router) repairCommunityOps(ctx context.Context, _ bool) (int, error) {
	type op struct {
		community, op, arg string
		phase              int
		started            int64
	}
	rows, err := rt.inst.db.QueryContext(ctx, `SELECT community_id, op, phase, arg, started_at FROM community_ops ORDER BY community_id`)
	if err != nil {
		return 0, fmt.Errorf("cells: repair ops: %w", err)
	}
	var ops []op
	for rows.Next() {
		var o op
		if err := rows.Scan(&o.community, &o.op, &o.phase, &o.arg, &o.started); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ops = append(ops, o)
	}
	_ = rows.Close()
	n := 0
	var errs []error
	for _, o := range ops {
		var err error
		switch o.op {
		case "restore":
			err = rt.resumeRestore(ctx, o.community, o.phase, o.arg)
		default:
			err = rt.finishTakeDown(ctx, o.community, o.op, o.started)
		}
		n++
		errs = append(errs, err)
	}
	return n, errors.Join(errs...)
}

func (rt *Router) repairAccountDeletes(ctx context.Context, _ bool) (int, error) {
	ids, err := rt.inst.int64s(ctx, `SELECT id FROM accounts WHERE state = 'deleting' ORDER BY id`)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, id := range ids {
		errs = append(errs, rt.finishAccountDelete(ctx, id))
	}
	return len(ids), errors.Join(errs...)
}

// Removal and leave: a removing link whose removal did not finish.
func (rt *Router) repairRemovals(ctx context.Context, _ bool) (int, error) {
	rows, err := rt.inst.db.QueryContext(ctx,
		`SELECT account_id, community_id, principal_id, link_ref, state FROM membership_links WHERE state = 'removing' ORDER BY community_id, account_id`)
	if err != nil {
		return 0, fmt.Errorf("cells: repair removals: %w", err)
	}
	var links []Link
	for rows.Next() {
		var l Link
		if err := rows.Scan(&l.AccountID, &l.CommunityID, &l.PrincipalID, &l.Ref, &l.State); err != nil {
			_ = rows.Close()
			return 0, err
		}
		links = append(links, l)
	}
	_ = rows.Close()
	var errs []error
	for _, l := range links {
		errs = append(errs, rt.finishRemoval(ctx, "repair_remove", l))
	}
	return len(links), errors.Join(errs...)
}

// Joins: finalize a ticket the cell holds, expire one it does not, and
// disable a principal the cell holds for a ticket that is gone with no link
// (an orphan).
func (rt *Router) repairJoins(ctx context.Context, atStart bool) (int, error) {
	type pending struct {
		ticket    []byte
		account   int64
		community string
		ref       []byte
		exp       int64
	}
	rows, err := rt.inst.db.QueryContext(ctx, `SELECT ticket, account_id, community_id, link_ref, expires_at FROM pending_joins ORDER BY expires_at`)
	if err != nil {
		return 0, fmt.Errorf("cells: repair joins: %w", err)
	}
	var ps []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.ticket, &p.account, &p.community, &p.ref, &p.exp); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ps = append(ps, p)
	}
	_ = rows.Close()
	n := 0
	var errs []error
	for _, p := range ps {
		cell := rt.cell(p.community)
		if cell == nil {
			continue
		}
		pid, found, err := cell.ticketHolder(ctx, p.ticket)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if found {
			ref, ok, err := cell.LinkRef(ctx, pid)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			n++
			if ok && bytes.Equal(ref, p.ref) {
				errs = append(errs, rt.finishJoin(ctx, p.ticket, p.account, p.community, pid, p.ref, "repair/join"))
				continue
			}
			// The cell's principal does not carry the ticket's ref: never
			// bind it. Drop the ticket; the orphan sweep disables it.
			errs = append(errs, rt.dropTicket(ctx, p.ticket))
			continue
		}
		if atStart || p.exp <= rt.inst.now().UnixMilli() {
			n++
			errs = append(errs, rt.dropTicket(ctx, p.ticket))
		}
	}
	// Orphans: a cell ticket with no pending join and no link carrying its
	// principal's ref. Pending is read before the link, so a join whose
	// step 3 commits between the reads is seen through one or the other.
	for _, cell := range rt.cellList() {
		tickets, err := cell.tickets(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, t := range tickets {
			var k int
			if err := rt.inst.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_joins WHERE ticket = ?`, t.ticket).Scan(&k); err != nil {
				errs = append(errs, err)
				continue
			}
			if k > 0 {
				continue
			}
			ref, ok, err := cell.LinkRef(ctx, t.principal)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if ok {
				if err := rt.inst.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM membership_links WHERE community_id = ? AND link_ref = ?`,
					cell.ID, ref).Scan(&k); err != nil {
					errs = append(errs, err)
					continue
				}
				if k > 0 {
					continue
				}
			}
			enabled, err := cell.principalEnabled(ctx, t.principal)
			if err != nil || !enabled {
				errs = append(errs, err)
				continue
			}
			n++
			errs = append(errs, rt.callStep("repair/orphan", func() error { return cell.disablePrincipal(ctx, t.principal) }))
		}
	}
	return n, errors.Join(errs...)
}

func (rt *Router) dropTicket(ctx context.Context, ticket []byte) error {
	return rt.instStep(ctx, "repair/join_expire", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM pending_joins WHERE ticket = ?`, ticket)
		return err
	})
}

type cellTicket struct {
	ticket    []byte
	principal int64
}

func (c *Cell) tickets(ctx context.Context) ([]cellTicket, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return nil, err
	}
	rows, err := c.side.QueryContext(ctx, `SELECT ticket, principal_id FROM instance_join_ticket ORDER BY principal_id`)
	if err != nil {
		return nil, fmt.Errorf("cells: tickets: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []cellTicket
	for rows.Next() {
		var t cellTicket
		if err := rows.Scan(&t.ticket, &t.principal); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Claims: a proved claim without a live link redoes steps 2 and 3.
func (rt *Router) repairClaims(ctx context.Context, _ bool) (int, error) {
	rows, err := rt.inst.db.QueryContext(ctx,
		`SELECT id, account_id, community_id, principal_id, link_ref FROM link_claims WHERE state = 'proved' ORDER BY id`)
	if err != nil {
		return 0, fmt.Errorf("cells: repair claims: %w", err)
	}
	var cs []linkClaim
	for rows.Next() {
		var c linkClaim
		if err := rows.Scan(&c.id, &c.account, &c.community, &c.principal, &c.ref); err != nil {
			_ = rows.Close()
			return 0, err
		}
		cs = append(cs, c)
	}
	_ = rows.Close()
	var errs []error
	for _, c := range cs {
		if err := rt.finishClaim(ctx, c); err != nil && !errors.Is(err, ErrClaimConflict) {
			errs = append(errs, err)
		}
	}
	return len(cs), errors.Join(errs...)
}

// Break-glass: an expired open grant is ended in the cell and closed; an
// open grant whose cell principal never appeared is closed (never created).
func (rt *Router) repairBreakGlass(ctx context.Context, atStart bool) (int, error) {
	bgs, err := rt.inst.breakGlassRows(ctx, `closed_at IS NULL`)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	now := rt.inst.now().UnixMilli()
	for _, b := range bgs {
		if b.exp <= now {
			n++
			errs = append(errs, rt.finishBreakGlass(ctx, b, "repair_bg"))
			continue
		}
		cell := rt.cell(b.community)
		if cell == nil {
			continue
		}
		_, ok, err := cell.principalByRef(ctx, b.ref)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok && rt.graceOver(atStart, b.created) {
			n++
			errs = append(errs, rt.finishBreakGlass(ctx, b, "repair_bg"))
		}
	}
	return n, errors.Join(errs...)
}

// Codes: close cell links the index closed; at start (or past the grace)
// drop index rows with no code; at start rebuild index rows for cell codes
// the index lacks (a restored or imported file brings its codes).
func (rt *Router) repairCodes(ctx context.Context, atStart bool) (int, error) {
	n, err := rt.closeIndexedLinks(ctx, "repair/codes")
	if err != nil {
		return n, err
	}
	communities, err := rt.inst.communityCount(ctx)
	if err != nil {
		return n, err
	}
	var errs []error
	for _, cell := range rt.cellList() {
		cellCodes, err := cell.codes(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rows, err := rt.inst.db.QueryContext(ctx, `SELECT code_hash, created_at FROM code_index WHERE community_id = ?`, cell.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		indexed := map[string]int64{}
		for rows.Next() {
			var h string
			var at int64
			if err := rows.Scan(&h, &at); err != nil {
				errs = append(errs, err)
				break
			}
			indexed[h] = at
		}
		_ = rows.Close()
		var drop []string
		for h, at := range indexed {
			if _, ok := cellCodes[h]; !ok && rt.graceOver(atStart, at) {
				drop = append(drop, h)
			}
		}
		type add struct{ hash, kind string }
		var adds []add
		if atStart {
			for h, kind := range cellCodes {
				if _, ok := indexed[h]; !ok {
					adds = append(adds, add{h, kind})
				}
			}
		}
		if len(drop) == 0 && len(adds) == 0 {
			continue
		}
		n += len(drop) + len(adds)
		errs = append(errs, rt.instStep(ctx, "repair/code_index", func(ctx context.Context, tx *sql.Tx) error {
			for _, h := range drop {
				if _, err := tx.ExecContext(ctx, `DELETE FROM code_index WHERE code_hash = ?`, h); err != nil {
					return err
				}
			}
			now := rt.inst.now().UnixMilli()
			for _, a := range adds {
				var closed any
				if (a.kind == string(CodeReset) || a.kind == string(CodeEnrollment)) && communities >= 2 {
					closed = now
				}
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO code_index (code_hash, community_id, kind, created_at, closed_at) VALUES (?, ?, ?, ?, ?)`,
					a.hash, cell.ID, a.kind, now, closed); err != nil {
					return err
				}
			}
			return nil
		}))
	}
	return n, errors.Join(errs...)
}

// codes returns every code hash the cell holds (any state), with its kind.
func (c *Cell) codes(ctx context.Context) (map[string]string, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, q := range []string{
		`SELECT code_hash, 'invite' FROM invites`,
		`SELECT code_hash, purpose FROM sign_in_links`,
		`SELECT token_hash, 'hook' FROM hooks`,
	} {
		rows, err := c.side.QueryContext(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("cells: codes: %w", err)
		}
		for rows.Next() {
			var h, k string
			if err := rows.Scan(&h, &k); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[h] = k
		}
		_ = rows.Close()
	}
	return out, nil
}

// Links: every live link of an active community is checked both ways; a
// mismatch is suspended (DR with skewed snapshots), never rebound.
func (rt *Router) repairLinks(ctx context.Context, _ bool) (int, error) {
	coms, err := rt.inst.Communities(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, com := range coms {
		cell := rt.cell(com.ID)
		if cell == nil || com.State != "active" {
			continue
		}
		links, err := rt.inst.LinksOfCommunity(ctx, com.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, l := range links {
			if l.State != "live" {
				continue
			}
			ref, ok, err := cell.LinkRef(ctx, l.PrincipalID)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !ok || !bytes.Equal(ref, l.Ref) {
				n++
				errs = append(errs, rt.inst.suspendLink(ctx, l.AccountID, com.ID, l.Ref))
			}
		}
	}
	return n, errors.Join(errs...)
}

// Shadows, the first writer of the terminal record:
//   - a shadow revoked in the cell with no SHADOW_REVOCATION row: write it;
//   - a SHADOW_REVOCATION row, or a dead instance credential, whose shadow
//     is live: terminal record first, then revoke it in the cell.
func (rt *Router) repairShadows(ctx context.Context, _ bool) (int, error) {
	n := 0
	var errs []error
	for _, cell := range rt.cellList() {
		id := cell.ID
		shadows, err := cell.Shadows(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, sh := range shadows {
			if sh.Revoked {
				terminal, err := rt.inst.ShadowRevoked(ctx, sh.InstanceCredentialID, id)
				if err != nil || terminal {
					errs = append(errs, err)
					continue
				}
				n++
				errs = append(errs, rt.instStep(ctx, "repair/terminal", func(ctx context.Context, tx *sql.Tx) error {
					err := rt.inst.recordShadowRevocation(ctx, tx, sh.InstanceCredentialID, id)
					return err
				}))
				continue
			}
			terminal, err := rt.inst.ShadowRevoked(ctx, sh.InstanceCredentialID, id)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			_, err = rt.inst.CredentialByID(ctx, sh.InstanceCredentialID)
			dead := errors.Is(err, ErrInvalid)
			if err != nil && !dead {
				errs = append(errs, err)
				continue
			}
			if !terminal && !dead {
				continue
			}
			n++
			rt.forget(id, sh.ID)
			if err := rt.instStep(ctx, "repair/terminal", func(ctx context.Context, tx *sql.Tx) error {
				err := rt.inst.recordShadowRevocation(ctx, tx, sh.InstanceCredentialID, id)
				return err
			}); err != nil {
				errs = append(errs, err)
				continue
			}
			errs = append(errs, rt.callStep("repair/revoke", func() error { return cell.RevokeShadow(ctx, sh.ID) }))
		}
	}
	return n, errors.Join(errs...)
}

func (in *Instance) int64s(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := in.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("cells: query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
