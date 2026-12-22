package cells

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
)

// The §4.5 crash matrix (I-42): every row, every point a row reaches, both
// crash modes. For each case:
//
//  1. build the fixture and the row's preconditions;
//  2. run the row with one point failed (fail mode) or killed (kill mode);
//  3. in kill mode, abandon the process state and reopen the files;
//  4. assert the intermediate state fails closed: a grant row grants
//     nothing, and a revoke row refuses once any write has committed;
//  5. repair (the runtime pass after a failure, the start-up pass after a
//     kill), then assert a second pass does nothing (convergence);
//  6. assert the row's outcome (done or not, from the point) and its
//     no-orphan, no-resurrection checks;
//  7. if the row did not take effect, run it again and assert it does.

type woCase struct {
	f *fixture
	// Row state.
	tok       string
	cred      Credential
	acct      Account
	code      string
	principal int64
	shadow    Shadow
	snapshot  string
	bg        int64
	pushReg   string
	k, l      Credential
	kTok, lTk string
}

type woRow struct {
	name string
	// grant: the probe is false before and true once done. Otherwise the
	// probe is true before and false once done, unless preClosed (the
	// probe is false throughout: the row only completes bookkeeping).
	grant, preClosed bool
	single           bool // a single-community fixture (alpha only)
	// commit is the first point from which the repair pass rolls the row
	// forward; a crash before it leaves the row not done.
	commit string
	setup  func(c *woCase)
	run    func(c *woCase) error
	probe  func(c *woCase) bool
	check  func(c *woCase, done bool)
	retry  bool
}

func (f *fixture) access(tok, slug string) bool {
	return f.do("GET", "/c/"+slug+"/v1/whoami", tok, nil).code == 200
}

func (f *fixture) use(tok, slug string) {
	f.t.Helper()
	if !f.access(tok, slug) {
		f.t.Fatalf("setup: %s refused", slug)
	}
}

func (f *fixture) count(db execer, q string, args ...any) int {
	f.t.Helper()
	var n int
	if err := db.QueryRowContext(f.ctx, q, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (f *fixture) terminal(credID int64, c *Cell) bool {
	f.t.Helper()
	ok, err := f.inst.ShadowRevoked(f.ctx, credID, c.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

func (f *fixture) linkState(a Account, communityID string) string {
	f.t.Helper()
	l, ok, err := f.inst.LinkOf(f.ctx, a.ID, communityID)
	if err != nil {
		f.t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return l.State
}

func (f *fixture) enabled(c *Cell, pid int64) bool {
	f.t.Helper()
	ok, err := c.principalEnabled(f.ctx, pid)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

func (f *fixture) makeOwner(c *Cell, pid int64) {
	f.t.Helper()
	if _, err := c.side.ExecContext(f.ctx, `UPDATE principals SET role = 'operator', owner = 1 WHERE id = ?`, pid); err != nil {
		f.t.Fatal(err)
	}
}

// codeIndexConsistent: every index row of a community has a code in its
// cell, and every cell code has an index row (no orphan either way).
func (f *fixture) codeIndexConsistent(c *Cell) {
	f.t.Helper()
	codes, err := c.codes(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	rows, err := f.inst.db.QueryContext(f.ctx, `SELECT code_hash FROM code_index WHERE community_id = ?`, c.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	indexed := map[string]bool{}
	for rows.Next() {
		var h string
		_ = rows.Scan(&h)
		indexed[h] = true
	}
	_ = rows.Close()
	for h := range indexed {
		if _, ok := codes[h]; !ok {
			f.t.Errorf("%s: index row with no code (orphan)", c.Slug)
		}
	}
	for h := range codes {
		if !indexed[h] {
			f.t.Errorf("%s: code with no index row", c.Slug)
		}
	}
}

func (f *fixture) redeemable(code string) bool {
	f.t.Helper()
	if code == "" {
		return false
	}
	_, _, ok, err := f.rt.RedeemableCode(f.ctx, code)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

// authRow is the password / sign-out-everywhere / reset / disable row.
func authRow(kind AuthChange) woRow {
	return woRow{
		name:   "auth_" + string(kind),
		commit: "auth/1+",
		setup: func(c *woCase) {
			f := c.f
			f.use(f.annTok, "alpha")
			f.use(f.annTok, "bravo")
			sh := f.shadowOf(f.alpha, f.annCred.ID)
			reg, err := f.alpha.Store.CreatePushRegistration(f.ctx, sh.ID, pushTarget("auth"), time.Now())
			if err != nil {
				f.t.Fatal(err)
			}
			c.pushReg = reg.ID
		},
		run: func(c *woCase) error { return c.f.rt.ChangeAccountAuth(c.f.ctx, c.f.ann.ID, kind) },
		probe: func(c *woCase) bool {
			return c.f.access(c.f.annTok, "alpha") || c.f.access(c.f.annTok, "bravo")
		},
		check: func(c *woCase, done bool) {
			f := c.f
			if !done {
				return
			}
			for _, cell := range []*Cell{f.alpha, f.bravo} {
				if sh := f.shadowOf(cell, f.annCred.ID); !sh.Revoked {
					f.t.Errorf("%s: shadow of a dead credential still live after repair", cell.Slug)
				}
			}
			if live, _ := f.alpha.Store.PushRegistrationLive(f.ctx, c.pushReg, time.Now()); live {
				f.t.Error("push still live for a dead credential after repair")
			}
			f.use(f.benTok, "bravo")
			f.advance(time.Second)
			_, fresh := f.issue(f.ann, audienceInstance)
			got := f.access(fresh, "alpha")
			if kind == AuthDisable && got {
				f.t.Error("disabled account entered with a new credential")
			}
			if kind != AuthDisable && !got {
				f.t.Error("new sign-in refused after the auth change")
			}
		},
	}
}

func removalRow(op string) woRow {
	return woRow{
		name:   op,
		commit: op + "/1+",
		setup: func(c *woCase) {
			f := c.f
			if op == "leave" {
				c.acct, c.tok, c.cred, c.principal = f.ann, f.annTok, f.annCred, f.annB
				f.use(f.annTok, "alpha")
				f.use(f.annTok, "bravo")
				return
			}
			c.acct, c.tok, c.cred, c.principal = f.dora, f.doraTok, f.doraCred, f.doraA
			f.use(f.doraTok, "alpha")
		},
		run: func(c *woCase) error {
			cid := "c-alpha"
			if op == "leave" {
				cid = "c-bravo"
			}
			return c.f.rt.RemoveMember(c.f.ctx, op, c.acct.ID, cid)
		},
		probe: func(c *woCase) bool {
			if op == "leave" {
				return c.f.access(c.tok, "bravo")
			}
			return c.f.access(c.tok, "alpha")
		},
		retry: true,
		check: func(c *woCase, done bool) {
			f := c.f
			cell := f.alpha
			if op == "leave" {
				cell = f.bravo
				f.use(f.annTok, "alpha") // the other community is untouched
			}
			state := f.linkState(c.acct, cell.ID)
			if state == "removing" || state == "suspended" {
				f.t.Errorf("link left %s after repair", state)
			}
			if done {
				if state != "removed" {
					f.t.Errorf("link = %q, want removed", state)
				}
				if f.enabled(cell, c.principal) {
					f.t.Error("removed principal still enabled")
				}
				if sh := f.shadowOf(cell, c.cred.ID); !sh.Revoked || !f.terminal(c.cred.ID, cell) {
					f.t.Error("removed member's shadow not terminal")
				}
				return
			}
			if state != "live" || !f.enabled(cell, c.principal) {
				f.t.Errorf("not-done removal changed state: link %q", state)
			}
		},
	}
}

func suspendRow(op string) woRow {
	return woRow{
		name:   op + "_community",
		commit: op + "/1+",
		setup: func(c *woCase) {
			c.f.use(c.f.benTok, "bravo")
			c.f.bravo.StartJobs()
		},
		run: func(c *woCase) error {
			if op == "delete" {
				return c.f.rt.DeleteCommunity(c.f.ctx, "c-bravo")
			}
			return c.f.rt.SuspendCommunity(c.f.ctx, "c-bravo")
		},
		probe: func(c *woCase) bool { return c.f.access(c.f.benTok, "bravo") },
		retry: true,
		check: func(c *woCase, done bool) {
			f := c.f
			com, _, _ := f.inst.communityWhere(f.ctx, `id = ?`, "c-bravo")
			want := "active"
			if done {
				want = "suspended"
				if op == "delete" {
					want = "deleting"
				}
			}
			if com.State != want {
				f.t.Errorf("state = %q, want %q", com.State, want)
			}
			if done == f.bravo.JobsRunning() {
				f.t.Errorf("jobs running = %v with done = %v", f.bravo.JobsRunning(), done)
			}
			notes := f.count(f.bravo.side, `SELECT COUNT(*) FROM audit_events WHERE action = 'community_jobs_stopped'`)
			if (done && notes != 1) || (!done && notes != 0) {
				f.t.Errorf("audit notes = %d", notes)
			}
			if n := f.count(f.inst.db, `SELECT COUNT(*) FROM community_ops`); n != 0 {
				f.t.Errorf("journal rows left: %d", n)
			}
			f.use(f.annTok, "alpha")
		},
	}
}

func writeOrderRows() []woRow {
	return []woRow{
		{
			name: "join", grant: true, commit: "join/2+", retry: true,
			setup: func(c *woCase) {
				f := c.f
				code, err := f.rt.CreateCode(f.ctx, "c-alpha", CodeInvite, f.annA, 0)
				if err != nil {
					f.t.Fatal(err)
				}
				c.code = code
				c.acct = f.account("eve")
				c.cred, c.tok = f.issue(c.acct, audienceInstance)
			},
			run: func(c *woCase) error {
				_, err := c.f.rt.Join(c.f.ctx, c.acct.ID, c.code, "eve")
				return err
			},
			probe: func(c *woCase) bool { return c.f.access(c.tok, "alpha") },
			check: func(c *woCase, done bool) {
				f := c.f
				eves := f.count(f.alpha.side, `SELECT COUNT(*) FROM principals WHERE name = 'eve'`)
				uses := f.count(f.alpha.side, `SELECT uses FROM invites`)
				if n := f.count(f.inst.db, `SELECT COUNT(*) FROM pending_joins`); n != 0 {
					f.t.Errorf("pending tickets left: %d", n)
				}
				if done {
					if eves != 1 || uses != 1 || f.linkState(c.acct, "c-alpha") != "live" || f.redeemable(c.code) {
						f.t.Errorf("done join: principals %d, uses %d, link %q", eves, uses, f.linkState(c.acct, "c-alpha"))
					}
					return
				}
				if eves != 0 || uses != 0 || f.linkState(c.acct, "c-alpha") != "" || !f.redeemable(c.code) {
					f.t.Errorf("not-done join left principals %d, uses %d (code must stay unspent)", eves, uses)
				}
			},
		},
		removalRow("remove"),
		removalRow("leave"),
		authRow(AuthPassword),
		authRow(AuthSignOutAll),
		authRow(AuthReset),
		authRow(AuthDisable),
		{
			name: "role_change", commit: "role/1+",
			setup: func(c *woCase) {
				f := c.f
				f.makeOwner(f.alpha, f.annA)
				f.use(f.doraTok, "alpha")
				sh := f.shadowOf(f.alpha, f.doraCred.ID)
				if _, err := f.alpha.Store.CreatePushRegistration(f.ctx, sh.ID, pushTarget("role"), time.Now()); err != nil {
					f.t.Fatal(err)
				}
			},
			run: func(c *woCase) error {
				_, err := c.f.rt.ChangeRole(c.f.ctx, "c-alpha", c.f.annA, c.f.doraA, store.RoleOperator, nil)
				return err
			},
			probe: func(c *woCase) bool { return c.f.access(c.f.doraTok, "alpha") },
			check: func(c *woCase, done bool) {
				f := c.f
				role := ""
				_ = f.alpha.side.QueryRowContext(f.ctx, `SELECT role FROM principals WHERE id = ?`, f.doraA).Scan(&role)
				epochs := f.count(f.alpha.side, `SELECT COALESCE(SUM(epoch), 0) FROM authority_epochs WHERE principal_id = ?`, f.doraA)
				if n := f.countShadows(f.alpha, f.doraCred.ID); n != 1 {
					f.t.Errorf("dora's shadows = %d, want 1 (never re-minted)", n)
				}
				if done {
					if role != "operator" || epochs != 1 || !f.terminal(f.doraCred.ID, f.alpha) {
						f.t.Errorf("done role change: role %q, epoch %d, terminal %v", role, epochs, f.terminal(f.doraCred.ID, f.alpha))
					}
					return
				}
				if role != "member" || epochs != 0 {
					f.t.Errorf("not-done role change: role %q, epoch %d", role, epochs)
				}
			},
		},
		{
			name: "shadow_revocation", commit: "revoke/1+", retry: true,
			setup: func(c *woCase) { c.f.use(c.f.annTok, "bravo"); c.f.use(c.f.annTok, "alpha") },
			run:   func(c *woCase) error { return c.f.rt.RevokeShadowIn(c.f.ctx, c.f.annCred.ID, "c-bravo") },
			probe: func(c *woCase) bool { return c.f.access(c.f.annTok, "bravo") },
			check: func(c *woCase, done bool) {
				f := c.f
				f.use(f.annTok, "alpha")
				if n := f.countShadows(f.bravo, f.annCred.ID); n != 1 {
					f.t.Errorf("shadows = %d, want 1", n)
				}
				if done != f.shadowOf(f.bravo, f.annCred.ID).Revoked || done != f.terminal(f.annCred.ID, f.bravo) {
					f.t.Errorf("revoked/terminal disagree with done=%v", done)
				}
			},
		},
		{
			// The router's lazy writer: the cell revokes a shadow alone (an
			// operator's DELETE /v1/credentials/{id}), the router meets it.
			name: "cell_revoke_lazy_terminal", commit: "cellrevoke/1+",
			setup: func(c *woCase) { c.f.use(c.f.annTok, "alpha"); c.shadow = c.f.shadowOf(c.f.alpha, c.f.annCred.ID) },
			run: func(c *woCase) error {
				f := c.f
				if err := f.rt.callStep("cellrevoke/1", func() error {
					return f.alpha.Store.RevokeCredential(f.ctx, "system", c.shadow.ID)
				}); err != nil {
					return err
				}
				f.do("GET", "/c/alpha/v1/whoami", f.annTok, nil)
				return nil
			},
			probe: func(c *woCase) bool { return c.f.access(c.f.annTok, "alpha") },
			check: func(c *woCase, done bool) {
				f := c.f
				if done && !f.terminal(f.annCred.ID, f.alpha) {
					f.t.Error("no terminal record after repair")
				}
				if n := f.countShadows(f.alpha, f.annCred.ID); n != 1 {
					f.t.Errorf("shadows = %d, want 1 (never re-minted)", n)
				}
				f.use(f.annTok, "bravo")
			},
		},
		{
			// The repair pass as the writer of the terminal record.
			name: "cell_revoke_repair_terminal", preClosed: true, commit: "repair/terminal",
			setup: func(c *woCase) {
				f := c.f
				f.use(f.annTok, "alpha")
				sh := f.shadowOf(f.alpha, f.annCred.ID)
				if err := f.alpha.Store.RevokeCredential(f.ctx, "system", sh.ID); err != nil {
					f.t.Fatal(err)
				}
			},
			run: func(c *woCase) error { _, err := c.f.rt.RepairPass(c.f.ctx, false); return err },
			probe: func(c *woCase) bool {
				// Read the state without a request: a request would write the
				// record lazily and hide the repair writer.
				sh := c.f.shadowOf(c.f.alpha, c.f.annCred.ID)
				return !sh.Revoked
			},
			check: func(c *woCase, _ bool) {
				f := c.f
				if !f.terminal(f.annCred.ID, f.alpha) {
					f.t.Error("repair did not write the terminal record")
				}
				if f.access(f.annTok, "alpha") || f.countShadows(f.alpha, f.annCred.ID) != 1 {
					f.t.Error("revoked pair re-entered or re-minted")
				}
			},
		},
		suspendRow("suspend"),
		suspendRow("delete"),
		{
			name: "restore", commit: "restore/1+", retry: true,
			setup: func(c *woCase) {
				f := c.f
				f.use(f.benTok, "bravo")
				c.snapshot = filepath.Join(f.dir, "bravo-backup.db")
				if err := f.bravo.Snapshot(f.ctx, c.snapshot); err != nil {
					f.t.Fatal(err)
				}
				f.advance(time.Second)
				// K: issued after the backup, used in bravo, revoked by the
				// cell alone. L: issued after the backup, never revoked.
				c.k, c.kTok = f.issue(f.ann, audienceInstance)
				f.use(c.kTok, "bravo")
				sh := f.shadowOf(f.bravo, c.k.ID)
				if err := f.bravo.Store.RevokeCredential(f.ctx, "system", sh.ID); err != nil {
					f.t.Fatal(err)
				}
				c.l, c.lTk = f.issue(f.ann, audienceInstance)
				f.use(c.lTk, "bravo")
				f.advance(time.Second)
			},
			run:   func(c *woCase) error { return c.f.rt.RestoreCommunity(c.f.ctx, "c-bravo", c.snapshot) },
			probe: func(c *woCase) bool { return c.f.access(c.f.benTok, "bravo") },
			check: func(c *woCase, done bool) {
				f := c.f
				com, _, _ := f.inst.communityWhere(f.ctx, `id = ?`, "c-bravo")
				if com.State != "active" || f.count(f.inst.db, `SELECT COUNT(*) FROM community_ops`) != 0 {
					f.t.Errorf("state %q or journal left", com.State)
				}
				if !done {
					if com.RestoreGeneration != 0 {
						f.t.Error("not-done restore bumped the generation")
					}
					return
				}
				checkRestored(c)
			},
		},
		{
			name: "second_community", single: true, commit: "create/1+", retry: true,
			setup: func(c *woCase) {
				f := c.f
				f.makeOwner(f.alpha, f.annA)
				code, err := f.rt.CreateCode(f.ctx, "c-alpha", CodeReset, f.annA, f.doraA)
				if err != nil {
					f.t.Fatal(err)
				}
				c.code = code
				if c.kTok, err = f.rt.CreateCode(f.ctx, "c-alpha", CodeInvite, f.annA, 0); err != nil {
					f.t.Fatal(err)
				}
			},
			run: func(c *woCase) error {
				_, err := c.f.rt.CreateCommunity(c.f.ctx, "c-bravo", "bravo", c.f.cellDir("bravo"))
				c.f.refresh()
				return err
			},
			probe: func(c *woCase) bool { return c.f.redeemable(c.code) },
			check: func(c *woCase, done bool) {
				f := c.f
				n, _ := f.inst.communityCount(f.ctx)
				closedIx := f.count(f.inst.db, `SELECT COUNT(*) FROM code_index WHERE kind = 'reset' AND closed_at IS NOT NULL`)
				closedCell := f.count(f.alpha.side, `SELECT COUNT(*) FROM sign_in_links WHERE purpose = 'reset' AND closed_at IS NOT NULL`)
				if done && (n != 2 || closedIx != 1 || closedCell != 1) {
					f.t.Errorf("done: communities %d, index closed %d, cell closed %d", n, closedIx, closedCell)
				}
				if !done && (n != 1 || closedIx != 0 || closedCell != 0) {
					f.t.Errorf("not done: communities %d, index closed %d, cell closed %d", n, closedIx, closedCell)
				}
				if !f.redeemable(c.kTok) {
					f.t.Error("an invite was closed with the reset links")
				}
			},
		},
		{
			name: "code_creation", grant: true, commit: "code/2+", retry: true,
			setup: func(*woCase) {},
			run: func(c *woCase) error {
				code, err := c.f.rt.CreateCode(c.f.ctx, "c-bravo", CodeInvite, c.f.benB, 0)
				if err == nil {
					c.code = code
				}
				return err
			},
			probe: func(c *woCase) bool { return c.f.redeemable(c.code) },
			check: func(c *woCase, _ bool) {
				c.f.codeIndexConsistent(c.f.bravo)
				c.f.codeIndexConsistent(c.f.alpha)
			},
		},
		{
			name: "account_delete", commit: "delete_account/1+",
			setup: func(c *woCase) { c.f.use(c.f.annTok, "alpha"); c.f.use(c.f.annTok, "bravo") },
			run:   func(c *woCase) error { return c.f.rt.DeleteAccount(c.f.ctx, c.f.ann.ID) },
			probe: func(c *woCase) bool {
				return c.f.access(c.f.annTok, "alpha") || c.f.access(c.f.annTok, "bravo")
			},
			check: func(c *woCase, done bool) {
				f := c.f
				var state string
				_ = f.inst.db.QueryRowContext(f.ctx, `SELECT state FROM accounts WHERE id = ?`, f.ann.ID).Scan(&state)
				if done {
					if state != "deleted" || f.enabled(f.alpha, f.annA) || f.enabled(f.bravo, f.annB) ||
						f.linkState(f.ann, "c-alpha") != "removed" || f.linkState(f.ann, "c-bravo") != "removed" {
						f.t.Errorf("done delete: state %q", state)
					}
				} else if state != "active" || !f.enabled(f.alpha, f.annA) {
					f.t.Errorf("not-done delete: state %q", state)
				}
				f.use(f.benTok, "bravo")
				f.use(f.doraTok, "alpha")
			},
		},
		{
			name: "link_claim", grant: true, commit: "claim/1+", retry: true,
			setup: func(c *woCase) {
				f := c.f
				c.principal = f.principal(f.bravo, "carol")
				if err := f.inst.PutClaimMaterial(f.ctx, "c-bravo", c.principal, []byte("hash")); err != nil {
					f.t.Fatal(err)
				}
				c.acct = f.account("carol")
				c.cred, c.tok = f.issue(c.acct, audienceInstance)
			},
			run:   func(c *woCase) error { return c.f.rt.ClaimLink(c.f.ctx, c.acct.ID, "c-bravo", c.principal) },
			probe: func(c *woCase) bool { return c.f.access(c.tok, "bravo") },
			check: func(c *woCase, done bool) {
				f := c.f
				material := f.count(f.inst.db, `SELECT COUNT(*) FROM claim_material`)
				_, hasRef, _ := f.bravo.LinkRef(f.ctx, c.principal)
				if n := f.count(f.inst.db, `SELECT COUNT(*) FROM link_claims WHERE state = 'proved'`); n != 0 {
					f.t.Errorf("proved claims left: %d", n)
				}
				if done && (material != 0 || !hasRef || f.linkState(c.acct, "c-bravo") != "live") {
					f.t.Errorf("done claim: material %d, cell ref %v, link %q", material, hasRef, f.linkState(c.acct, "c-bravo"))
				}
				if !done && (material != 1 || hasRef || f.linkState(c.acct, "c-bravo") != "") {
					f.t.Errorf("not-done claim: material %d, cell ref %v", material, hasRef)
				}
			},
		},
		{
			name: "break_glass_open", grant: true, commit: "bg/2+", retry: true,
			setup: func(c *woCase) {
				c.acct = c.f.account("ia")
				c.cred, c.tok = c.f.issue(c.acct, audienceInstance)
			},
			run: func(c *woCase) error {
				_, err := c.f.rt.OpenBreakGlass(c.f.ctx, c.acct.ID, "c-bravo", "spike", time.Hour)
				return err
			},
			probe: func(c *woCase) bool { return c.f.access(c.tok, "bravo") },
			check: func(c *woCase, done bool) {
				f := c.f
				open := f.count(f.inst.db, `SELECT COUNT(*) FROM break_glass WHERE closed_at IS NULL`)
				bgPrincipals := f.count(f.bravo.side, `SELECT COUNT(*) FROM principals WHERE name LIKE 'break-glass-%' AND disabled_at IS NULL`)
				if done && (open != 1 || bgPrincipals != 1) {
					f.t.Errorf("done: open rows %d, principals %d", open, bgPrincipals)
				}
				if !done && (open != 0 || bgPrincipals != 0) {
					f.t.Errorf("not done: open rows %d, principals %d", open, bgPrincipals)
				}
			},
		},
		{
			name: "break_glass_expiry", preClosed: true, commit: "bgx/1",
			setup: func(c *woCase) {
				f := c.f
				c.acct = f.account("ia")
				c.cred, c.tok = f.issue(c.acct, audienceInstance)
				id, err := f.rt.OpenBreakGlass(f.ctx, c.acct.ID, "c-bravo", "spike", time.Hour)
				if err != nil {
					f.t.Fatal(err)
				}
				c.bg = id
				f.use(c.tok, "bravo")
				f.advance(time.Hour + time.Second)
			},
			run:   func(c *woCase) error { return c.f.rt.ExpireBreakGlass(c.f.ctx, c.bg) },
			probe: func(c *woCase) bool { return c.f.access(c.tok, "bravo") },
			check: func(c *woCase, _ bool) {
				f := c.f
				if n := f.count(f.inst.db, `SELECT COUNT(*) FROM break_glass WHERE closed_at IS NULL`); n != 0 {
					f.t.Errorf("open break-glass rows: %d", n)
				}
				if n := f.count(f.bravo.side, `SELECT COUNT(*) FROM principals WHERE name LIKE 'break-glass-%' AND disabled_at IS NULL`); n != 0 {
					f.t.Errorf("live break-glass principals: %d", n)
				}
				if sh := f.shadowOf(f.bravo, c.cred.ID); !sh.Revoked {
					f.t.Error("break-glass shadow live after expiry")
				}
			},
		},
	}
}

// checkRestored is I-50 after a completed restore of bravo.
func checkRestored(c *woCase) {
	f := c.f
	com, _, _ := f.inst.communityWhere(f.ctx, `id = ?`, "c-bravo")
	if com.RestoreGeneration != 1 {
		f.t.Errorf("restore generation = %d, want 1", com.RestoreGeneration)
	}
	if f.access(c.kTok, "bravo") || f.access(c.lTk, "bravo") || f.access(f.benTok, "bravo") {
		f.t.Error("a credential issued before the restore entered bravo")
	}
	if !f.terminal(c.k.ID, f.bravo) {
		f.t.Error("K's revocation did not survive the restore")
	}
	if n := f.countShadows(f.bravo, c.k.ID); n != 0 {
		f.t.Errorf("K minted a shadow in the restored file: %d", n)
	}
	if !f.access(c.kTok, "alpha") || !f.access(c.lTk, "alpha") {
		f.t.Error("K or L refused in alpha")
	}
	shadows, err := f.bravo.Shadows(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, sh := range shadows {
		if !sh.Revoked {
			f.t.Errorf("restored file holds a live shadow %d", sh.ID)
		}
	}
	f.advance(time.Second)
	_, fresh := f.issue(f.ben, audienceInstance)
	if !f.access(fresh, "bravo") {
		f.t.Error("a new sign-in after the restore was refused")
	}
}

// runCrashing runs fn and turns an injected kill into killed = true.
func runCrashing(fn func() error) (killed bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(crashSignal); !ok {
				panic(r)
			}
			killed = true
		}
	}()
	return false, fn()
}

func dedupe(ps []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range ps {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func indexOf(ps []string, p string) int {
	for i, q := range ps {
		if q == p {
			return i
		}
	}
	return -1
}

// rowPoints runs the row once, uncrashed, and records its points.
func rowPoints(t *testing.T, row woRow) []string {
	f := newFixtureOpts(t, !row.single)
	c := &woCase{f: f}
	row.setup(c)
	rec := Recorder()
	f.rt.SetInjector(rec)
	if err := row.run(c); err != nil {
		t.Fatalf("uncrashed run: %v", err)
	}
	f.rt.SetInjector(nil)
	f.refresh()
	if got, want := row.probe(c), row.grant; got != want && !row.preClosed {
		t.Fatalf("uncrashed run: probe = %v, want %v", got, want)
	}
	row.check(c, true)
	return dedupe(rec.Points())
}

func TestWriteOrderCrashMatrix(t *testing.T) {
	for _, row := range writeOrderRows() {
		t.Run(row.name, func(t *testing.T) {
			points := rowPoints(t, row)
			commit := indexOf(points, row.commit)
			if commit < 0 {
				t.Fatalf("commit point %q not among %v", row.commit, points)
			}
			t.Logf("points: %v", points)
			// The last point is "after the last commit": the row is done.
			for i, p := range points[:len(points)-1] {
				for _, mode := range []CrashMode{CrashFail, CrashKill} {
					t.Run(fmt.Sprintf("%s/%s", p, mode), func(t *testing.T) {
						runCrashCase(t, row, p, i >= commit, i > 0, mode)
					})
				}
			}
		})
	}
}

func runCrashCase(t *testing.T, row woRow, point string, done, committed bool, mode CrashMode) {
	f := newFixtureOpts(t, !row.single)
	c := &woCase{f: f}
	row.setup(c)
	pre := !row.grant && !row.preClosed
	if got := row.probe(c); got != pre {
		t.Fatalf("before: probe = %v, want %v", got, pre)
	}
	k := FailAt(point, mode)
	f.rt.SetInjector(k)
	killed, _ := runCrashing(func() error { return row.run(c) })
	f.rt.SetInjector(nil)
	if !k.Hit() {
		t.Fatalf("point %s not reached", point)
	}
	if mode == CrashKill {
		if !killed {
			t.Fatal("kill did not unwind")
		}
		f.reopen()
	}
	f.refresh()
	// Every intermediate state fails closed.
	open := row.probe(c)
	switch {
	case row.grant && open:
		t.Errorf("intermediate state after %s grants access", point)
	case !row.grant && committed && open:
		t.Errorf("intermediate state after %s fails open", point)
	}
	if mode == CrashFail {
		f.advance(2 * repairGrace)
		if _, err := f.rt.RepairPass(f.ctx, false); err != nil {
			t.Fatalf("repair: %v", err)
		}
	} else if err := f.rt.Start(f.ctx); err != nil {
		t.Fatalf("start-up repair: %v", err)
	}
	f.refresh()
	if n, err := f.rt.RepairPass(f.ctx, false); err != nil || n != 0 {
		t.Errorf("second repair pass: %d actions, %v; want 0 (converged)", n, err)
	}
	want := row.grant == done
	if row.preClosed {
		want = false
	}
	if got := row.probe(c); got != want {
		t.Errorf("after repair: probe = %v, want %v (done = %v)", got, want, done)
	}
	row.check(c, done)
	if !done && row.retry {
		if err := row.run(c); err != nil {
			t.Fatalf("retry: %v", err)
		}
		f.refresh()
		if got := row.probe(c); got != (row.grant && !row.preClosed) {
			t.Errorf("retry: probe = %v", got)
		}
	}
}

var _ = sql.ErrNoRows
