// Package communities is the multi-community isolation suite of
// docs/design/multi-community/04-data-model-threats.md §4.4: rows I-1 to
// I-53, each asking whether one community can see or touch another's data,
// run against several communities served by one process.
//
// It is not e2e/community (singular), which is the single-server community
// model's suite (roles, invites, the plaza) and stays separate: this suite
// is about two or more communities in one host.
//
// # Route families
//
// Every row is asked under up to three route families:
//
//   - /c/<slug>/... : a community by its slug. P2's host (internal/cellhost)
//     serves only this family: it strips /c/<slug> and hands the request to
//     that community's cell, a server.Server over its own conch.db.
//   - root (/v1/..., /mcp): the default community, for every client that
//     predates multi-community. P3's router adds it, once communities are
//     enabled; the P2 host answers every root path with its one 404.
//   - /v1/instance/... : the instance's own routes (accounts, sessions,
//     codes, hooks, the summary stream). P3 adds them, with the identity
//     plane.
//
// # Phases
//
// P2 (cells, this package's first rows, issue #3289) has no identity plane:
// each community has its own people and credentials, and a credential of one
// is unknown to the others. So P2 runs each row in the form that needs no
// instance.db, no router and no links, under /c/<slug>/ only: a bravo
// credential on alpha's routes is a 401, byte for byte the 401 of a
// credential no community issued, rather than 04's 404 as a ghost. The rows
// it runs, and the test that runs each, are in rows_p2_test.go. P3 adds the
// router, shared members and agents, the ghost forms and the root and
// /v1/instance/ families; P4 to P7 add the rows of their own work (lifecycle,
// clients, media, portability); P8 runs every row under all three families
// for every route. Every row not run yet is in the pending table
// (pending.go), with its phase and issue, and a coverage test fails on a row
// in neither.
//
// # The world
//
// Two communities, alpha and bravo, seeded so that every id collides
// (principal 1, channel 1 "general", message 1, approval 1, file 1, the same
// member name and the same file bytes in both), each with private markers of
// its own; world_test.go describes it. Most rows run the host in-process
// over internal/cellhost, as e2e/internal/cellhostd does, since they need
// its lifecycle calls, its admission options or its metrics; the
// cross-community credential rows and I-24's log check also run against the
// cellhostd binary itself, the latter over the directories cellhostd makes.
//
// The suite needs no network beyond loopback, no LiveKit and no browser, and
// runs in the go-test job with the rest of the Go packages.
package communities
