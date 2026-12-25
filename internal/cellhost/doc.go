// Package cellhost runs several communities' servers in one process: the cell
// host of multi-community P2 (ADR-024 Decision 5; design
// docs/design/multi-community/10-p2-cells.md, part A; issue #3281).
//
// A cell is one server.Server over one community's store, in its own data
// directory. The host opens each cell through the one sequence of the design
// (store open, which migrates and runs the approval gate check, then
// server.New, then Server.Run), dispatches /c/<slug>/ to an active cell's
// handler, and stops and starts one cell without touching its peers. A cell
// whose open fails at any step is quarantined, and the only way out of
// quarantine is Start, which runs the whole open again: there is no option,
// flag or call that brings a cell up without a passing open.
//
// The host is test-only in P2 (decision Q1): conchd never builds one, and its
// only binary is the e2e test daemon of #3282. It is not a router. It has no
// identity plane, reads no credential, header or body, and has no root
// community; each cell authenticates its own credentials exactly as a
// single-mode conchd does. Every request it does not hand to an active cell,
// an unknown slug included, gets one fixed 404, so the host is no existence or
// health oracle (§10.2.5).
//
// The package needs no SQL of its own and imports no database/sql, so the
// message-visibility guard of internal/server (issue #116) is untouched.
//
// Each cell's approvals manager is its Server's own: Server.Run rehydrates
// its timers before the cell is active and closes it when the cell stops
// (#3283), and a rehydrate failure quarantines the cell alone.
//
// Dispatch runs every request through per-cell admission (admission.go,
// §10.3, issue #3285) unless the host has one cell or admission is disabled.
//
// With voice, every cell names its rooms under a prefix of its own, and one
// room poller lists the shared LiveKit for all of them and gates every
// orphan sweep on all cells being active (rooms.go, issue #3288).
//
// Out of this package for now: the shared hash pools and budgets (#3284,
// #3286) and metrics (#3287).
package cellhost
