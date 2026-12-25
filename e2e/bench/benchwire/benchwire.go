// Package benchwire is the harness-internal protocol between the benchmark
// driver (e2e/bench) and its setup-C process (e2e/internal/cellhostd), issues
// #3206 and #3282.
//
// Input and output: the JSON body of cellhostd's admin listener, which only
// the driver calls, to learn each community's operator before a run. It owns
// nothing else. These are not product wire shapes: no client of conchd ever
// sees them, and the route exists only in a test binary. Everything the
// measured load says to either setup is a pkg/schema type.
package benchwire

// CommunitiesPath lists the communities cellhostd made, with each operator's
// credential (GET, admin listener only, loopback).
const CommunitiesPath = "/bench/admin/communities"

// Community is one community cellhostd serves.
type Community struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	OperatorID    int64  `json:"operator_id"`
	OperatorToken string `json:"operator_token"`
}

// Communities is the answer of CommunitiesPath.
type Communities struct {
	Communities []Community `json:"communities"`
}
