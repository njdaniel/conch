// Package cells is the P1 spike for multi-community instances (ADR-024,
// issue #3205). It lives on the spike/multi-community-p1 branch only and
// never merges to main.
//
// Input: HTTP requests at one instance front, under the root (the default
// community), /c/<slug>/ (a community) or /v1/instance/ (the instance).
// Output: each request answered by the unmodified internal/server handler of
// exactly one community, under that community's shadow credential, or a
// uniform refusal. It owns instance.db (accounts, the single credential
// resolver, the community registry, membership links and terminal shadow
// revocations), the identity side tables in each community's conch.db, and
// the two D2b approaches compared on the slice of sessions, push, voice
// holders and owner protection: shadow rows (Router, Cell) and the rewrite
// (Rewrite).
//
// Findings are in docs/design/multi-community/spike-p1-report.md.
package cells
