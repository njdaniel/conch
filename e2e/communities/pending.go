package communities

// The pending table: every row of the isolation matrix (04 §4.4, I-1 to
// I-53) and of the failure benchmarks (08 §8.2, B-4) that this suite does not
// run yet, in the form named, with the phase that makes it runnable and the
// issue that carries it. A row of the P2 suite that runs one form of a row
// (I-1's P2 form, a 401 as unknown) can still list its later form (I-1's
// 404 as a ghost) here. TestEveryRowIsCoveredOrPending fails on an I-row in
// neither this table nor the suite's own (rows_p2_test.go), so a gap is
// always visible.
//
// Issue numbers: a phase whose child issues are not filed yet (P3 to P8; 09
// §9.3 sketches them) points at the epic, #3017. When a phase's issues are
// filed, its rows here are given them, and each issue moves its rows from
// this table into the suite.

// pendingRow is one row, or one form of a row, not yet run here.
type pendingRow struct {
	// id is the row's id in 04 §4.4 ("I-12") or 08 §8.2 ("B-4").
	id string
	// form says which part of the row is pending, when the suite runs
	// another part; empty when the whole row is pending.
	form string
	// phase is the roadmap phase (09 §9.2) whose work the row needs.
	phase string
	// issue carries the row.
	issue int
	// needs is what the row needs that P2 lacks.
	needs string
}

// epic is the multi-community epic, for a phase whose issues are not filed.
const epic = 3017

// The phases a pending row may name: 09 §9.2's, and the managed-host
// requirements of revision 5, which are issues of their own (#3260, #3261).
var phases = map[string]bool{"P2": true, "P3": true, "P4": true, "P5": true, "P6": true, "P7": true, "P8": true, "managed-host": true}

var pending = []pendingRow{
	{id: "I-1", form: "404 as a ghost, no marker", phase: "P3", issue: epic, needs: "the router and shared identity: in P2 a bravo member is unknown to alpha, so the P2 form is a 401"},
	{id: "I-2", form: "refused as a ghost", phase: "P3", issue: epic, needs: "the router and shared identity (P2 form: 401 as unknown)"},
	{id: "I-3", phase: "P3", issue: epic, needs: "the shared member S and the router's Conch-Community header"},
	{id: "I-4", form: "under /v1/instance/ and root", phase: "P3", issue: epic, needs: "the shared agent G and the router; the /c/ form runs here"},
	{id: "I-5", phase: "P3", issue: epic, needs: "a shared agent G whose one credential reaches two communities"},
	{id: "I-6", form: "MB as a member of both, and the instance summary stream", phase: "P5", issue: epic, needs: "shared members and /v1/instance/ws; the per-cell socket form runs here"},
	{id: "I-7", phase: "P3", issue: epic, needs: "a shared member S with a name in each community, and the directory under links"},
	{id: "I-8", phase: "P3", issue: epic, needs: "root routes for the default community and /v1/instance/codes/{code}"},
	{id: "I-9", phase: "P3", issue: epic, needs: "pairwise membership links"},
	{id: "I-10", form: "404 as a ghost for a shared member", phase: "P3", issue: epic, needs: "the router (P2 form: 401 as unknown, and the blobs apart)"},
	{id: "I-11", phase: "P6", issue: epic, needs: "per-cell media namespaces and negative media E2E"},
	{id: "I-12", form: "OB lists or kicks rooms: bravo's rooms only", phase: "P2", issue: 3288, needs: "the per-cell room prefix and the shared LiveKit poller, not on main yet"},
	{id: "I-13", form: "refused as a ghost for a shared operator", phase: "P3", issue: epic, needs: "the router and shared identity (P2 form: OB's credential is a 401 on every alpha route)"},
	{id: "I-14", form: "a shared member MB deciding, under the router", phase: "P3", issue: epic, needs: "the router in front of every decide route (P2 form: the chain in alpha only, approvals_test.go)"},
	{id: "I-15", phase: "P4", issue: epic, needs: "the instance audit and its mirrored rows"},
	{id: "I-16", phase: "P5", issue: epic, needs: "per-community ntfy topics from an instance allowlist, with no fallback (each cell's own topics are pinned by approvals_test.go)"},
	{id: "I-17", phase: "P4", issue: epic, needs: "the instance admin IA and break-glass"},
	{id: "I-18", phase: "P3", issue: epic, needs: "a shared member S and per-community membership"},
	{id: "I-19", phase: "P4", issue: epic, needs: "community delete and transfer"},
	{id: "I-20", phase: "P7", issue: epic, needs: "per-community restore"},
	{id: "I-21", phase: "P7", issue: epic, needs: "hardened import and claims"},
	{id: "I-22", phase: "P5", issue: epic, needs: "voice across community switches"},
	{id: "I-23", form: "alpha within the B-3 margin, measured on a quiet host", phase: "P2", issue: 3290, needs: "the B-3 rerun (the functional form runs here)"},
	{id: "I-25", form: "against the default community via root paths, with the compat-list clients", phase: "P3", issue: epic, needs: "communities enable and the root default; the single-mode half is every existing e2e suite passing on main, which needs no code here"},
	{id: "I-26", phase: "P3", issue: epic, needs: "community-qualified decisions and the community field"},
	{id: "I-27", phase: "P3", issue: epic, needs: "community-qualified door runs"},
	{id: "I-28", phase: "P3", issue: epic, needs: "audience rules for community-minted credentials and links"},
	{id: "I-29", phase: "P3", issue: epic, needs: "forwarded resets and the switch-over to two communities"},
	{id: "I-30", phase: "P4", issue: epic, needs: "IA resets and disables of authority holders"},
	{id: "I-31", phase: "P4", issue: epic, needs: "the break-glass class"},
	{id: "I-32", phase: "P3", issue: epic, needs: "instance sessions and the legacy holder L"},
	{id: "I-33", phase: "P3", issue: epic, needs: "session class and per-community proofs"},
	{id: "I-34", phase: "P3", issue: epic, needs: "the router's authentication before the slug (the P2 host tells an active cell from an unknown slug by its 401, accepted for a test-only host, 10 §10.2.5)"},
	{id: "I-35", phase: "P3", issue: epic, needs: "root routes for the default community"},
	{id: "I-36", phase: "P5", issue: epic, needs: "the instance ntfy allowlist"},
	{id: "I-37", phase: "P7", issue: epic, needs: "owner and IA exports"},
	{id: "I-38", phase: "P7", issue: epic, needs: "per-community restore and suspended links"},
	{id: "I-39", phase: "P7", issue: epic, needs: "claims"},
	{id: "I-40", phase: "P3", issue: epic, needs: "communities enable and disable"},
	{id: "I-41", phase: "P7", issue: epic, needs: "multi-mode upgrade and rollback scripts"},
	{id: "I-42", phase: "P3", issue: epic, needs: "the §4.5 operations and the repair pass on main (the spike's crash injection was branch-only)"},
	{id: "I-43", phase: "P3", issue: epic, needs: "root /v1/login against the default community"},
	{id: "I-44", phase: "P3", issue: epic, needs: "static MCP tokens under the router"},
	{id: "I-45", form: "the P2 half: the socket cap per (community, cell credential) and the lockout per community", phase: "P2", issue: 3286, needs: "the instance budgets, in review (PR #3313), with rows in internal/cellhost"},
	{id: "I-45", form: "the cap per instance credential across communities", phase: "P3", issue: epic, needs: "instance credentials"},
	{id: "I-46", phase: "P3", issue: epic, needs: "terminal shadow revocation"},
	{id: "I-47", phase: "P3", issue: epic, needs: "instance sessions"},
	{id: "I-48", phase: "P3", issue: epic, needs: "terminal shadow revocation"},
	{id: "I-49", phase: "P3", issue: epic, needs: "step-up into the operator class"},
	{id: "I-50", phase: "P3", issue: epic, needs: "proofs keyed to the restore generation"},
	{id: "I-51", phase: "P3", issue: epic, needs: "/v1/instance/hooks/{token}"},
	{id: "I-52", phase: "managed-host", issue: 3260, needs: "externally managed grants"},
	{id: "I-53", phase: "managed-host", issue: 3261, needs: "the full-instance restore held closed"},
	{id: "B-4", form: "a handler panic recovered per request", phase: "P2", issue: 3281, needs: "a way to panic a handler through the public API; internal/cellhost's TestPanicInOneCell runs it in-package"},
	{id: "B-4", form: "one community's disk quota filled", phase: "P6", issue: epic, needs: "per-community quotas"},
}
