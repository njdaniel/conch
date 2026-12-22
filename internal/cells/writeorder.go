package cells

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/njdaniel/conch/internal/server/names"
	"github.com/njdaniel/conch/internal/server/store"
)

// writeOrderSchema is what instance.db gains for the §4.5 rows (04 §4.1):
// pending join tickets, the code index, the claim store, break-glass, the
// instance audit and a journal for the multi-step community operations.
const writeOrderSchema = `
CREATE TABLE IF NOT EXISTS pending_joins (
	ticket BLOB PRIMARY KEY,
	account_id INTEGER NOT NULL REFERENCES accounts(id),
	community_id TEXT NOT NULL REFERENCES communities(id),
	link_ref BLOB NOT NULL UNIQUE,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS code_index (
	code_hash TEXT PRIMARY KEY,
	community_id TEXT NOT NULL REFERENCES communities(id),
	kind TEXT NOT NULL CHECK (kind IN ('invite', 'sign_in', 'reset', 'enrollment', 'hook')),
	created_at INTEGER NOT NULL,
	closed_at INTEGER
);
CREATE TABLE IF NOT EXISTS link_claims (
	id INTEGER PRIMARY KEY,
	account_id INTEGER NOT NULL REFERENCES accounts(id),
	community_id TEXT NOT NULL REFERENCES communities(id),
	principal_id INTEGER NOT NULL,
	link_ref BLOB NOT NULL UNIQUE,
	state TEXT NOT NULL CHECK (state IN ('proved', 'linked', 'refused'))
);
CREATE TABLE IF NOT EXISTS claim_material (
	community_id TEXT NOT NULL REFERENCES communities(id),
	principal_id INTEGER NOT NULL,
	material BLOB NOT NULL,
	PRIMARY KEY (community_id, principal_id)
);
CREATE TABLE IF NOT EXISTS break_glass (
	id INTEGER PRIMARY KEY,
	account_id INTEGER NOT NULL REFERENCES accounts(id),
	community_id TEXT NOT NULL REFERENCES communities(id),
	reason TEXT NOT NULL,
	link_ref BLOB NOT NULL UNIQUE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	closed_at INTEGER
);
CREATE TABLE IF NOT EXISTS instance_audit (
	id INTEGER PRIMARY KEY,
	community_id TEXT,
	actor TEXT NOT NULL,
	action TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS community_ops (
	community_id TEXT PRIMARY KEY REFERENCES communities(id),
	op TEXT NOT NULL CHECK (op IN ('restore', 'suspend', 'delete')),
	phase INTEGER NOT NULL,
	arg TEXT NOT NULL DEFAULT '',
	started_at INTEGER NOT NULL
);
`

// The grace a runtime repair pass gives an in-flight operation before it
// treats the operation's first write as abandoned. The start-up pass gives
// none: nothing is in flight before the router serves.
const repairGrace = time.Minute

// Errors of the write-order operations.
var (
	ErrCodeUnknown   = errors.New("cells: code unknown, used, closed or expired")
	ErrNoLink        = errors.New("cells: no such link")
	ErrClaimConflict = errors.New("cells: principal already linked")
	ErrBusy          = errors.New("cells: community is not active")
)

// ---------------------------------------------------------------------------
// Instance helpers.

func (in *Instance) audit(ctx context.Context, tx execer, communityID, actor, action, detail string) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO instance_audit (community_id, actor, action, detail, created_at) VALUES (?, ?, ?, ?, ?)`,
		communityID, actor, action, detail, in.now().UnixMilli())
	if err != nil {
		return fmt.Errorf("cells: instance audit: %w", err)
	}
	return nil
}

// Communities lists the registry.
func (in *Instance) Communities(ctx context.Context) ([]Community, error) {
	rows, err := in.db.QueryContext(ctx, `SELECT id FROM communities ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("cells: communities: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("cells: communities: %w", err)
		}
		ids = append(ids, id)
	}
	_ = rows.Close()
	out := make([]Community, 0, len(ids))
	for _, id := range ids {
		c, _, err := in.communityWhere(ctx, `id = ?`, id)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// suspendLink marks a live link whose two halves disagree as suspended, for
// an instance admin to review.
func (in *Instance) suspendLink(ctx context.Context, accountID int64, communityID string, ref []byte) error {
	return in.tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE membership_links SET state = 'suspended' WHERE account_id = ? AND community_id = ? AND link_ref = ? AND state = 'live'`,
			accountID, communityID, ref)
		if err != nil {
			return fmt.Errorf("cells: suspend link: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return in.audit(ctx, tx, communityID, "system", "link_suspended_mismatch", fmt.Sprintf("account:%d", accountID))
		}
		return nil
	})
}

// credentialIDsOf returns every credential id of an account, live or not.
func (in *Instance) credentialIDsOf(ctx context.Context, accountID int64) (map[int64]bool, error) {
	rows, err := in.db.QueryContext(ctx, `SELECT id FROM credentials WHERE account_id = ?`, accountID)
	if err != nil {
		return nil, fmt.Errorf("cells: credentials of: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("cells: credentials of: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Cell helpers (each is a store path a P3 store package would own).

// disablePrincipal disables a principal through today's store path, which
// revokes every credential of it (so every shadow), ends its sessions, push
// and calls and closes its sockets. Already disabled is success.
func (c *Cell) disablePrincipal(ctx context.Context, principalID int64) error {
	if err := cellCallAllowed(ctx); err != nil {
		return err
	}
	_, err := c.Store.DisablePrincipal(ctx, "system", principalID)
	if errors.Is(err, store.ErrPrincipalNotFound) {
		return nil
	}
	return err
}

// principalEnabled reports whether a principal exists and is enabled.
func (c *Cell) principalEnabled(ctx context.Context, principalID int64) (bool, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return false, err
	}
	var disabled sql.NullInt64
	err := c.side.QueryRowContext(ctx, `SELECT disabled_at FROM principals WHERE id = ?`, principalID).Scan(&disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cells: principal: %w", err)
	}
	return !disabled.Valid, nil
}

// principalByRef finds the principal holding a link ref.
func (c *Cell) principalByRef(ctx context.Context, ref []byte) (int64, bool, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return 0, false, err
	}
	var id int64
	err := c.side.QueryRowContext(ctx, `SELECT principal_id FROM instance_link WHERE link_ref = ?`, ref).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("cells: principal by ref: %w", err)
	}
	return id, true, nil
}

func (c *Cell) appendAudit(ctx context.Context, tx execer, action, subject string) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO audit_events (actor, action, subject, detail, created_at) VALUES ('instance', ?, ?, '', ?)`,
		action, subject, time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("cells: cell audit: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Row: code creation. (1) CODE_INDEX row; (2) the community's code row.

// CodeKind is a kind of code the index routes.
type CodeKind string

// The code kinds.
const (
	CodeInvite     CodeKind = "invite"
	CodeSignIn     CodeKind = "sign_in"
	CodeReset      CodeKind = "reset"
	CodeEnrollment CodeKind = "enrollment"
)

// CreateCode makes a code in community X: an invite (subject ignored) or a
// sign-in, reset or enrollment link for subject, made by creator.
func (rt *Router) CreateCode(ctx context.Context, communityID string, kind CodeKind, creator, subject int64) (string, error) {
	cell := rt.cell(communityID)
	if cell == nil {
		return "", ErrBusy
	}
	code, err := newToken()
	if err != nil {
		return "", err
	}
	hash := store.HashInviteCode(code)
	now := rt.inst.now()
	if err := rt.instStep(ctx, "code/1", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO code_index (code_hash, community_id, kind, created_at) VALUES (?, ?, ?, ?)`,
			hash, communityID, string(kind), now.UnixMilli())
		return err
	}); err != nil {
		return "", err
	}
	exp := now.Add(24 * time.Hour).UnixMilli()
	if err := rt.cellStep(ctx, cell, "code/2", func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if kind == CodeInvite {
			_, err = tx.ExecContext(ctx,
				`INSERT INTO invites (kind, code_hash, created_by, created_at, expires_at, max_uses, credential_lifetime_ms)
				 VALUES ('personal', ?, ?, ?, ?, 1, 86400000)`, hash, creator, now.UnixMilli(), exp)
		} else {
			_, err = tx.ExecContext(ctx,
				`INSERT INTO sign_in_links (code_hash, principal_id, created_by, created_at, expires_at, purpose)
				 VALUES (?, ?, ?, ?, ?, ?)`, hash, subject, creator, now.UnixMilli(), exp, string(kind))
		}
		return err
	}); err != nil {
		return "", err
	}
	return code, nil
}

type codeIndexRow struct {
	hash, community, kind string
	created               int64
	closed                bool
}

func (in *Instance) codeIndex(ctx context.Context, hash string) (codeIndexRow, bool, error) {
	r := codeIndexRow{hash: hash}
	var closed sql.NullInt64
	err := in.db.QueryRowContext(ctx, `SELECT community_id, kind, created_at, closed_at FROM code_index WHERE code_hash = ?`, hash).
		Scan(&r.community, &r.kind, &r.created, &closed)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("cells: code index: %w", err)
	}
	r.closed = closed.Valid
	return r, true, nil
}

func (in *Instance) communityCount(ctx context.Context) (int, error) {
	var n int
	if err := in.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM communities`).Scan(&n); err != nil {
		return 0, fmt.Errorf("cells: community count: %w", err)
	}
	return n, nil
}

// cellCodeOpen reports whether the cell holds an open, unexpired, unspent
// code with this hash, and of which kind.
func (c *Cell) cellCodeOpen(ctx context.Context, db execer, hash string, now time.Time) (string, bool, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return "", false, err
	}
	var n int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM invites WHERE code_hash = ? AND closed_at IS NULL AND expires_at > ? AND (max_uses IS NULL OR uses < max_uses)`,
		hash, now.UnixMilli()).Scan(&n)
	if err != nil {
		return "", false, fmt.Errorf("cells: cell code: %w", err)
	}
	if n > 0 {
		return string(CodeInvite), true, nil
	}
	var purpose string
	err = db.QueryRowContext(ctx,
		`SELECT purpose FROM sign_in_links WHERE code_hash = ? AND closed_at IS NULL AND used_at IS NULL AND expires_at > ?`,
		hash, now.UnixMilli()).Scan(&purpose)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("cells: cell code: %w", err)
	}
	return purpose, true, nil
}

// RedeemableCode is what /v1/instance/codes/{code} decides before any
// redemption: the index routes the code to one community, the index row is
// open, the cell holds the open code, and a community-issued reset or
// enrollment link is refused while two or more communities exist (D9).
func (rt *Router) RedeemableCode(ctx context.Context, code string) (string, CodeKind, bool, error) {
	ix, ok, err := rt.inst.codeIndex(ctx, store.HashInviteCode(code))
	if err != nil || !ok || ix.closed {
		return "", "", false, err
	}
	kind := CodeKind(ix.kind)
	if kind == CodeReset || kind == CodeEnrollment {
		n, err := rt.inst.communityCount(ctx)
		if err != nil || n >= 2 {
			return "", "", false, err
		}
	}
	cell := rt.cell(ix.community)
	if cell == nil {
		return "", "", false, nil
	}
	com, ok, err := rt.inst.communityWhere(ctx, `id = ?`, ix.community)
	if err != nil || !ok || com.State != "active" {
		return "", "", false, err
	}
	got, open, err := cell.cellCodeOpen(ctx, cell.side, ix.hash, rt.inst.now())
	if err != nil || !open || got != ix.kind {
		return "", "", false, err
	}
	return ix.community, kind, true, nil
}

// ---------------------------------------------------------------------------
// Row: invite or link redemption (join).
//
//	(1) instance writes PENDING_JOIN(ticket, account, link_ref);
//	(2) the cell commits principal + invite use + instance_link(link_ref) +
//	    the ticket, in one transaction;
//	(3) the instance writes MEMBERSHIP_LINK(live, link_ref) and deletes the
//	    ticket.
//
// Slice 2 change: the link_ref is chosen by the instance at step 1 and kept
// in the ticket, so finalizing never takes a ref from the cell alone.

// Join redeems an invite code for an account, as member name.
func (rt *Router) Join(ctx context.Context, accountID int64, code, name string) (int64, error) {
	hash := store.HashInviteCode(code)
	ix, ok, err := rt.inst.codeIndex(ctx, hash)
	if err != nil {
		return 0, err
	}
	if !ok || ix.closed || ix.kind != string(CodeInvite) {
		return 0, ErrCodeUnknown
	}
	cell := rt.cell(ix.community)
	if cell == nil {
		return 0, ErrCodeUnknown
	}
	ticket, err := newRef()
	if err != nil {
		return 0, err
	}
	ref, err := newRef()
	if err != nil {
		return 0, err
	}
	now := rt.inst.now()
	if err := rt.instStep(ctx, "join/1", func(ctx context.Context, tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM membership_links WHERE account_id = ? AND community_id = ?`,
			accountID, ix.community).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("cells: join: already linked")
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO pending_joins (ticket, account_id, community_id, link_ref, expires_at) VALUES (?, ?, ?, ?, ?)`,
			ticket, accountID, ix.community, ref, now.Add(repairGrace).UnixMilli())
		return err
	}); err != nil {
		return 0, err
	}
	var principalID int64
	if err := rt.cellStep(ctx, cell, "join/2", func(ctx context.Context, tx *sql.Tx) error {
		// Allowed by the lock order: a cell transaction reads instance.db.
		// A ticket the repair pass already expired is not redeemed.
		live, err := rt.inst.pendingJoinLive(ctx, ticket)
		if err != nil {
			return err
		}
		if !live {
			return ErrCodeUnknown
		}
		principalID, err = redeemForLinkTx(ctx, tx, hash, name, ref, ticket, rt.inst.now())
		return err
	}); err != nil {
		return 0, err
	}
	return principalID, rt.finishJoin(ctx, ticket, accountID, ix.community, principalID, ref, "join/3")
}

func (in *Instance) pendingJoinLive(ctx context.Context, ticket []byte) (bool, error) {
	var exp int64
	err := in.db.QueryRowContext(ctx, `SELECT expires_at FROM pending_joins WHERE ticket = ?`, ticket).Scan(&exp)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cells: pending join: %w", err)
	}
	return exp > in.now().UnixMilli(), nil
}

// redeemForLinkTx is the cell half of a join: the store path P3 adds beside
// RedeemInvite, which mints no cell credential (the instance holds it).
func redeemForLinkTx(ctx context.Context, tx *sql.Tx, hash, name string, ref, ticket []byte, now time.Time) (int64, error) {
	var inviteID int64
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM invites WHERE code_hash = ? AND closed_at IS NULL AND expires_at > ? AND (max_uses IS NULL OR uses < max_uses)`,
		hash, now.UnixMilli()).Scan(&inviteID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrCodeUnknown
	}
	if err != nil {
		return 0, fmt.Errorf("cells: redeem: %w", err)
	}
	// The store's claimNameTx also refuses reserved and server names; the
	// spike takes only the keys (P3 moves this path into the store).
	keys := names.KeysOf(name)
	res, err := tx.ExecContext(ctx, `INSERT INTO principals (kind, name, name_key, name_skel, created_at, invite_id) VALUES ('human', ?, ?, ?, ?, ?)`,
		name, keys.Folded, keys.Skeletal, now.UnixMilli(), inviteID)
	if err != nil {
		return 0, fmt.Errorf("cells: redeem principal: %w", err)
	}
	pid, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE invites SET uses = uses + 1 WHERE id = ?`, inviteID); err != nil {
		return 0, fmt.Errorf("cells: redeem use: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO instance_link (principal_id, link_ref) VALUES (?, ?)`, pid, ref); err != nil {
		return 0, fmt.Errorf("cells: redeem link: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO instance_join_ticket (ticket, principal_id) VALUES (?, ?)`, ticket, pid); err != nil {
		return 0, fmt.Errorf("cells: redeem ticket: %w", err)
	}
	return pid, nil
}

// finishJoin is step 3: the live link, granted last, and the ticket gone.
func (rt *Router) finishJoin(ctx context.Context, ticket []byte, accountID int64, communityID string, principalID int64, ref []byte, point string) error {
	return rt.instStep(ctx, point, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO membership_links (account_id, community_id, principal_id, link_ref, state) VALUES (?, ?, ?, ?, 'live')
			 ON CONFLICT (account_id, community_id) DO NOTHING`, accountID, communityID, principalID, ref); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM pending_joins WHERE ticket = ?`, ticket)
		return err
	})
}

// ticketHolder asks the cell which principal holds a join ticket.
func (c *Cell) ticketHolder(ctx context.Context, ticket []byte) (int64, bool, error) {
	if err := cellCallAllowed(ctx); err != nil {
		return 0, false, err
	}
	var pid int64
	err := c.side.QueryRowContext(ctx, `SELECT principal_id FROM instance_join_ticket WHERE ticket = ?`, ticket).Scan(&pid)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("cells: ticket: %w", err)
	}
	return pid, true, nil
}

// ---------------------------------------------------------------------------
// Rows: removal or ban, and leave.
//
//	(1) link → removing, and the terminal record for each of the account's
//	    credentials in X, in one instance transaction;
//	(2) the cell disables the principal (revoking its shadows, ending its
//	    sessions, push and calls, closing its sockets);
//	(3) link → removed.
//
// Slice 2 change: the design's step 1 state is "suspended", which is also
// the state of a link the two-way check failed (DR skew, I-38). Repair
// re-runs step 2 for a suspended link whose principal is enabled; for a
// mismatch that would disable whoever now holds the principal id. The spike
// uses a distinct "removing" state.

// RemoveMember removes (or bans: the same writes) an account from X. op names
// the crash points ("remove" or "leave").
func (rt *Router) RemoveMember(ctx context.Context, op string, accountID int64, communityID string) error {
	link, ok, err := rt.inst.LinkOf(ctx, accountID, communityID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNoLink
	}
	if link.State == "removed" {
		return nil
	}
	creds, err := rt.inst.credentialIDsOf(ctx, accountID)
	if err != nil {
		return err
	}
	if err := rt.instStep(ctx, op+"/1", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE membership_links SET state = 'removing' WHERE account_id = ? AND community_id = ? AND state IN ('live', 'removing')`,
			accountID, communityID); err != nil {
			return err
		}
		for _, id := range sortedKeys(creds) {
			if err := rt.inst.recordShadowRevocation(ctx, tx, id, communityID); err != nil {
				return err
			}
		}
		return rt.inst.audit(ctx, tx, communityID, "system", "member_"+op, fmt.Sprintf("account:%d", accountID))
	}); err != nil {
		return err
	}
	return rt.finishRemoval(ctx, op, link)
}

func (rt *Router) finishRemoval(ctx context.Context, op string, link Link) error {
	cell := rt.cell(link.CommunityID)
	if cell == nil {
		return ErrBusy
	}
	rt.forgetPrincipal(ctx, cell, link.PrincipalID)
	if err := rt.callStep(op+"/2", func() error { return cell.disablePrincipal(ctx, link.PrincipalID) }); err != nil {
		return err
	}
	return rt.instStep(ctx, op+"/3", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE membership_links SET state = 'removed' WHERE account_id = ? AND community_id = ? AND state = 'removing'`,
			link.AccountID, link.CommunityID)
		return err
	})
}

// forgetPrincipal drops the cached bearers of a principal's shadows.
func (rt *Router) forgetPrincipal(ctx context.Context, cell *Cell, principalID int64) {
	shadows, err := cell.Shadows(ctx)
	if err != nil {
		return
	}
	for _, sh := range shadows {
		if sh.PrincipalID == principalID {
			rt.forget(cell.ID, sh.ID)
		}
	}
}

// ---------------------------------------------------------------------------
// Row: password change, sign out everywhere, recovery reset, account
// disable. (1) bump auth_generation (and disable) in instance.db; (2) fan out
// shadow revocation to every cell.

// AuthChange is a kind of account-wide credential end.
type AuthChange string

// The account-wide changes.
const (
	AuthPassword    AuthChange = "password"
	AuthSignOutAll  AuthChange = "signout_everywhere"
	AuthReset       AuthChange = "reset"
	AuthDisable     AuthChange = "disable"
	fanOutPointBase            = "auth/2"
)

// ChangeAccountAuth ends every credential of an account.
func (rt *Router) ChangeAccountAuth(ctx context.Context, accountID int64, kind AuthChange) error {
	if err := rt.instStep(ctx, "auth/1", func(ctx context.Context, tx *sql.Tx) error {
		q := `UPDATE accounts SET auth_generation = auth_generation + 1 WHERE id = ?`
		if kind == AuthDisable {
			q = `UPDATE accounts SET auth_generation = auth_generation + 1, disabled_at = COALESCE(disabled_at, ?) WHERE id = ?`
			_, err := tx.ExecContext(ctx, q, rt.inst.now().UnixMilli(), accountID)
			return err
		}
		_, err := tx.ExecContext(ctx, q, accountID)
		return err
	}); err != nil {
		return err
	}
	return rt.fanOutAccount(ctx, accountID, fanOutPointBase)
}

// fanOutAccount revokes, in every cell, the shadows of an account's dead
// credentials: terminal record first, then the cell.
func (rt *Router) fanOutAccount(ctx context.Context, accountID int64, point string) error {
	creds, err := rt.inst.credentialIDsOf(ctx, accountID)
	if err != nil {
		return err
	}
	for _, cell := range rt.cellList() {
		shadows, err := cell.Shadows(ctx)
		if err != nil {
			return err
		}
		var mine []Shadow
		for _, sh := range shadows {
			if creds[sh.InstanceCredentialID] && !sh.Revoked {
				mine = append(mine, sh)
			}
		}
		if len(mine) == 0 {
			continue
		}
		if err := rt.callStep(point+"."+cell.Slug, func() error {
			for _, sh := range mine {
				if _, err := rt.inst.CredentialByID(ctx, sh.InstanceCredentialID); !errors.Is(err, ErrInvalid) {
					if err != nil {
						return err
					}
					continue // still live: not this fan-out's to end
				}
				if err := rt.revokePair(ctx, cell, sh); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// revokePair is the shadow revocation row for one shadow: the terminal
// record, then the cell.
func (rt *Router) revokePair(ctx context.Context, cell *Cell, sh Shadow) error {
	if err := rt.inst.recordShadowRevocation(ctx, rt.inst.db, sh.InstanceCredentialID, cell.ID); err != nil {
		return err
	}
	rt.forget(cell.ID, sh.ID)
	return cell.RevokeShadow(ctx, sh.ID)
}

// ---------------------------------------------------------------------------
// Row: role change in X. (1) the cell commits role + epoch bump + the
// kept/push shadow revocations, all in X; (2) the instance writes a
// SHADOW_REVOCATION row for each revoked pair.

// ChangeRole changes a principal's role in X through today's store path.
func (rt *Router) ChangeRole(ctx context.Context, communityID string, actorID, targetID int64, role store.Role, owner *bool) (store.RoleChangeResult, error) {
	cell := rt.cell(communityID)
	if cell == nil {
		return store.RoleChangeResult{}, ErrBusy
	}
	var res store.RoleChangeResult
	if err := rt.callStep("role/1", func() error {
		var err error
		res, err = cell.Store.SetRole(ctx, fmt.Sprintf("principal:%d", actorID), actorID, targetID, role, owner)
		return err
	}); err != nil {
		return res, err
	}
	// The cell read is outside the instance transaction (lock order).
	shadows, err := cell.Shadows(ctx)
	if err != nil {
		return res, err
	}
	var revoked []Shadow
	for _, sh := range shadows {
		if sh.PrincipalID == targetID && sh.Revoked {
			revoked = append(revoked, sh)
			rt.forget(communityID, sh.ID)
		}
	}
	return res, rt.instStep(ctx, "role/2", func(ctx context.Context, tx *sql.Tx) error {
		for _, sh := range revoked {
			if err := rt.inst.recordShadowRevocation(ctx, tx, sh.InstanceCredentialID, communityID); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---------------------------------------------------------------------------
// Row: shadow revocation in X (an operator revoke, credentials/current, a
// disable, a removal). (1) the terminal record; (2) the cell revokes.

// RevokeShadowIn ends one (instance credential, community) pair.
func (rt *Router) RevokeShadowIn(ctx context.Context, credentialID int64, communityID string) error {
	if err := rt.instStep(ctx, "revoke/1", func(ctx context.Context, tx *sql.Tx) error {
		err := rt.inst.recordShadowRevocation(ctx, tx, credentialID, communityID)
		return err
	}); err != nil {
		return err
	}
	cell := rt.cell(communityID)
	if cell == nil {
		return nil
	}
	sh, found, err := cell.ShadowFor(ctx, credentialID)
	if err != nil || !found {
		return err
	}
	rt.forget(communityID, sh.ID)
	return rt.callStep("revoke/2", func() error { return cell.RevokeShadow(ctx, sh.ID) })
}

// ---------------------------------------------------------------------------
// Row: community suspend, delete. (1) state suspending (the router refuses);
// (2) stop the cell's jobs and timers, with an audit note in the cell;
// (3) suspended, or deleting (the 7-day hold).

// SuspendCommunity suspends X.
func (rt *Router) SuspendCommunity(ctx context.Context, communityID string) error {
	return rt.takeDown(ctx, communityID, "suspend")
}

// DeleteCommunity starts X's deletion hold.
func (rt *Router) DeleteCommunity(ctx context.Context, communityID string) error {
	return rt.takeDown(ctx, communityID, "delete")
}

func (rt *Router) takeDown(ctx context.Context, communityID, op string) error {
	started := rt.inst.now().UnixMilli()
	if err := rt.instStep(ctx, op+"/1", func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE communities SET state = 'suspending' WHERE id = ? AND state = 'active'`, communityID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrBusy
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO community_ops (community_id, op, phase, started_at) VALUES (?, ?, 1, ?)`,
			communityID, op, started)
		return err
	}); err != nil {
		return err
	}
	return rt.finishTakeDown(ctx, communityID, op, started)
}

func (rt *Router) finishTakeDown(ctx context.Context, communityID, op string, started int64) error {
	if cell := rt.cell(communityID); cell != nil {
		cell.StopJobs()
		// Approval deadlines are paused and resumed on reactivation; the
		// spike has no approvals manager per cell, so it records only the
		// audit note, once per operation.
		subject := fmt.Sprintf("%s:%d", op, started)
		if err := rt.cellStep(ctx, cell, op+"/2", func(ctx context.Context, tx *sql.Tx) error {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events WHERE action = 'community_jobs_stopped' AND subject = ?`, subject).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return nil
			}
			return cell.appendAudit(ctx, tx, "community_jobs_stopped", subject)
		}); err != nil {
			return err
		}
	}
	final := "suspended"
	if op == "delete" {
		final = "deleting"
	}
	return rt.instStep(ctx, op+"/3", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE communities SET state = ? WHERE id = ? AND state = 'suspending'`, final, communityID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM community_ops WHERE community_id = ?`, communityID)
		return err
	})
}

// ---------------------------------------------------------------------------
// Row: second community created. (1) in one instance transaction, register
// it and close every open community-issued reset and enrollment link in the
// index; (2) the cells close the links themselves. Redemption refuses those
// kinds whenever two or more communities exist, whatever the cell says.

// CreateCommunity registers a community and opens its cell in dir.
func (rt *Router) CreateCommunity(ctx context.Context, id, slug, dir string) (*Cell, error) {
	if err := rt.instStep(ctx, "create/1", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO communities (id, slug) VALUES (?, ?)`, id, slug); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM communities`).Scan(&n); err != nil {
			return err
		}
		if n < 2 {
			return nil
		}
		res, err := tx.ExecContext(ctx, `UPDATE code_index SET closed_at = ? WHERE kind IN ('reset', 'enrollment') AND closed_at IS NULL`,
			rt.inst.now().UnixMilli())
		if err != nil {
			return err
		}
		closed, _ := res.RowsAffected()
		return rt.inst.audit(ctx, tx, id, "system", "community_created", fmt.Sprintf("closed_links=%d", closed))
	}); err != nil {
		return nil, err
	}
	cell, err := OpenCell(ctx, id, slug, dir)
	if err != nil {
		return nil, err
	}
	rt.setCell(cell)
	cell.StartJobs()
	_, err = rt.closeIndexedLinks(ctx, "create/2")
	return cell, err
}

// closeIndexedLinks closes, in each cell, the open links whose index row is
// closed. It returns how many it closed.
func (rt *Router) closeIndexedLinks(ctx context.Context, point string) (int, error) {
	total := 0
	for _, cell := range rt.cellList() {
		hashes, err := rt.inst.closedLinkHashes(ctx, cell.ID)
		if err != nil {
			return total, err
		}
		if len(hashes) == 0 {
			continue
		}
		var n int64
		if err := rt.cellStep(ctx, cell, point+"."+cell.Slug, func(ctx context.Context, tx *sql.Tx) error {
			n = 0
			for _, h := range hashes {
				res, err := tx.ExecContext(ctx, `UPDATE sign_in_links SET closed_at = ? WHERE code_hash = ? AND closed_at IS NULL AND used_at IS NULL`,
					time.Now().UnixMilli(), h)
				if err != nil {
					return err
				}
				k, _ := res.RowsAffected()
				n += k
			}
			return nil
		}); err != nil {
			return total, err
		}
		total += int(n)
	}
	return total, nil
}

func (in *Instance) closedLinkHashes(ctx context.Context, communityID string) ([]string, error) {
	rows, err := in.db.QueryContext(ctx, `SELECT code_hash FROM code_index WHERE community_id = ? AND closed_at IS NOT NULL AND kind != 'invite' ORDER BY code_hash`, communityID)
	if err != nil {
		return nil, fmt.Errorf("cells: closed links: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Row: account delete. (1) account deleting, credentials refused; (2) every
// cell disables its principal; (3) tombstone.

// DeleteAccount deletes an account.
func (rt *Router) DeleteAccount(ctx context.Context, accountID int64) error {
	if err := rt.instStep(ctx, "delete_account/1", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE accounts SET state = 'deleting' WHERE id = ? AND state = 'active'`, accountID)
		return err
	}); err != nil {
		return err
	}
	return rt.finishAccountDelete(ctx, accountID)
}

func (rt *Router) finishAccountDelete(ctx context.Context, accountID int64) error {
	links, err := rt.inst.linksOfAccount(ctx, accountID)
	if err != nil {
		return err
	}
	for _, l := range links {
		cell := rt.cell(l.CommunityID)
		if cell == nil {
			continue
		}
		rt.forgetPrincipal(ctx, cell, l.PrincipalID)
		if err := rt.callStep("delete_account/2."+cell.Slug, func() error { return cell.disablePrincipal(ctx, l.PrincipalID) }); err != nil {
			return err
		}
	}
	return rt.instStep(ctx, "delete_account/3", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET state = 'deleted', username = 'deleted:' || id WHERE id = ? AND state = 'deleting'`, accountID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE membership_links SET state = 'removed' WHERE account_id = ?`, accountID)
		return err
	})
}

func (in *Instance) linksOfAccount(ctx context.Context, accountID int64) ([]Link, error) {
	rows, err := in.db.QueryContext(ctx,
		`SELECT community_id, principal_id, link_ref, state FROM membership_links WHERE account_id = ? ORDER BY community_id`, accountID)
	if err != nil {
		return nil, fmt.Errorf("cells: links of account: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Link
	for rows.Next() {
		l := Link{AccountID: accountID}
		if err := rows.Scan(&l.CommunityID, &l.PrincipalID, &l.Ref, &l.State); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Row: link claim (import). (1) LINK_CLAIM proved in the claim store, with
// the link_ref; (2) the cell writes instance_link(link_ref) for the
// principal; (3) the instance link goes live and that principal's claim
// material is wiped.
//
// Slice 2 change: the ref is chosen at step 1 and kept in the claim, so the
// repair pass can redo step 2 (the design's repair, "finish 3", would make
// a link live with no cell half after a crash between 1 and 2). Step 2
// never overwrites another ref: a principal already linked refuses.

// PutClaimMaterial stores an imported principal's claim material (test
// setup; the import itself is out of the slice).
func (in *Instance) PutClaimMaterial(ctx context.Context, communityID string, principalID int64, material []byte) error {
	_, err := in.db.ExecContext(ctx, `INSERT INTO claim_material (community_id, principal_id, material) VALUES (?, ?, ?)`,
		communityID, principalID, material)
	return err
}

// ClaimLink links an account to an imported principal whose claim it proved.
func (rt *Router) ClaimLink(ctx context.Context, accountID int64, communityID string, principalID int64) error {
	ref, err := newRef()
	if err != nil {
		return err
	}
	var claimID int64
	if err := rt.instStep(ctx, "claim/1", func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO link_claims (account_id, community_id, principal_id, link_ref, state) VALUES (?, ?, ?, ?, 'proved')`,
			accountID, communityID, principalID, ref)
		if err != nil {
			return err
		}
		claimID, err = res.LastInsertId()
		return err
	}); err != nil {
		return err
	}
	return rt.finishClaim(ctx, linkClaim{claimID, accountID, communityID, principalID, ref})
}

type linkClaim struct {
	id, account int64
	community   string
	principal   int64
	ref         []byte
}

func (rt *Router) finishClaim(ctx context.Context, c linkClaim) error {
	cell := rt.cell(c.community)
	if cell == nil {
		return ErrBusy
	}
	conflict := false
	if err := rt.cellStep(ctx, cell, "claim/2", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO instance_link (principal_id, link_ref) VALUES (?, ?) ON CONFLICT (principal_id) DO NOTHING`,
			c.principal, c.ref); err != nil {
			return err
		}
		var got []byte
		if err := tx.QueryRowContext(ctx, `SELECT link_ref FROM instance_link WHERE principal_id = ?`, c.principal).Scan(&got); err != nil {
			return err
		}
		conflict = !bytes.Equal(got, c.ref)
		return nil
	}); err != nil {
		return err
	}
	if conflict {
		if err := rt.inst.tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE link_claims SET state = 'refused' WHERE id = ?`, c.id)
			return err
		}); err != nil {
			return err
		}
		return ErrClaimConflict
	}
	return rt.instStep(ctx, "claim/3", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO membership_links (account_id, community_id, principal_id, link_ref, state) VALUES (?, ?, ?, ?, 'live')
			 ON CONFLICT (account_id, community_id) DO NOTHING`, c.account, c.community, c.principal, c.ref); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM claim_material WHERE community_id = ? AND principal_id = ?`, c.community, c.principal); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE link_claims SET state = 'linked' WHERE id = ?`, c.id)
		return err
	})
}

// ---------------------------------------------------------------------------
// Row: break-glass. (1) BREAK_GLASS row + instance audit; (2) the cell
// creates the restricted principal + community audit; (3) at expiry the cell
// disables it (revoking its shadows), then the instance closes the row.

// OpenBreakGlass opens a break-glass grant for an instance admin in X.
func (rt *Router) OpenBreakGlass(ctx context.Context, accountID int64, communityID, reason string, ttl time.Duration) (int64, error) {
	cell := rt.cell(communityID)
	if cell == nil {
		return 0, ErrBusy
	}
	ref, err := newRef()
	if err != nil {
		return 0, err
	}
	now := rt.inst.now()
	var id int64
	if err := rt.instStep(ctx, "bg/1", func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO break_glass (account_id, community_id, reason, link_ref, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
			accountID, communityID, reason, ref, now.UnixMilli(), now.Add(ttl).UnixMilli())
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return rt.inst.audit(ctx, tx, communityID, fmt.Sprintf("account:%d", accountID), "break_glass_opened", reason)
	}); err != nil {
		return 0, err
	}
	return id, rt.cellStep(ctx, cell, "bg/2", func(ctx context.Context, tx *sql.Tx) error {
		name := fmt.Sprintf("break-glass-%d", id)
		keys := names.KeysOf(name)
		res, err := tx.ExecContext(ctx, `INSERT INTO principals (kind, name, name_key, name_skel, created_at) VALUES ('human', ?, ?, ?, ?)`,
			name, keys.Folded, keys.Skeletal, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		pid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO instance_link (principal_id, link_ref) VALUES (?, ?)`, pid, ref); err != nil {
			return err
		}
		return cell.appendAudit(ctx, tx, "break_glass_principal_created", fmt.Sprintf("principal:%d", pid))
	})
}

type breakGlassRow struct {
	id, account  int64
	community    string
	ref          []byte
	created, exp int64
	closed       bool
}

func (in *Instance) breakGlassRows(ctx context.Context, where string, args ...any) ([]breakGlassRow, error) {
	rows, err := in.db.QueryContext(ctx,
		`SELECT id, account_id, community_id, link_ref, created_at, expires_at, closed_at IS NOT NULL FROM break_glass WHERE `+where+` ORDER BY id`, args...) // #nosec G202 -- where is a constant of this file
	if err != nil {
		return nil, fmt.Errorf("cells: break glass: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []breakGlassRow
	for rows.Next() {
		var b breakGlassRow
		if err := rows.Scan(&b.id, &b.account, &b.community, &b.ref, &b.created, &b.exp, &b.closed); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// breakGlassLink is the link an open, unexpired break-glass grant stands
// for, if the cell holds its principal.
func (rt *Router) breakGlassLink(ctx context.Context, accountID int64, communityID string, cell *Cell) (Link, bool, error) {
	bgs, err := rt.inst.breakGlassRows(ctx, `account_id = ? AND community_id = ? AND closed_at IS NULL AND expires_at > ?`,
		accountID, communityID, rt.inst.now().UnixMilli())
	if err != nil || len(bgs) == 0 {
		return Link{}, false, err
	}
	b := bgs[len(bgs)-1]
	pid, ok, err := cell.principalByRef(ctx, b.ref)
	if err != nil || !ok {
		return Link{}, false, err
	}
	return Link{AccountID: accountID, CommunityID: communityID, PrincipalID: pid, Ref: b.ref, State: "live"}, true, nil
}

// ExpireBreakGlass ends a break-glass grant (at or after its expiry).
func (rt *Router) ExpireBreakGlass(ctx context.Context, id int64) error {
	bgs, err := rt.inst.breakGlassRows(ctx, `id = ?`, id)
	if err != nil || len(bgs) == 0 {
		return err
	}
	return rt.finishBreakGlass(ctx, bgs[0], "bgx")
}

func (rt *Router) finishBreakGlass(ctx context.Context, b breakGlassRow, op string) error {
	if cell := rt.cell(b.community); cell != nil {
		pid, ok, err := cell.principalByRef(ctx, b.ref)
		if err != nil {
			return err
		}
		if ok {
			rt.forgetPrincipal(ctx, cell, pid)
			if err := rt.callStep(op+"/1", func() error { return cell.disablePrincipal(ctx, pid) }); err != nil {
				return err
			}
		}
	}
	return rt.instStep(ctx, op+"/2", func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE break_glass SET closed_at = ? WHERE id = ? AND closed_at IS NULL`, rt.inst.now().UnixMilli(), b.id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return rt.inst.audit(ctx, tx, b.community, "system", "break_glass_closed", fmt.Sprintf("break_glass:%d", b.id))
		}
		return nil
	})
}

// sortedKeys is a small helper for deterministic loops.
func sortedKeys(m map[int64]bool) []int64 {
	out := make([]int64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
