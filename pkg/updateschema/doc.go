// Package updateschema holds the signed desktop update wire shapes (ADR-022,
// docs/design/desktop-updates.md, issue #2972) and the release evidence
// records: the update feed, its signature list, the trusted key list, the
// release manifest, the evidence records, and their strict parse, validate,
// sign and verify functions.
//
// It is split out of pkg/schema (issue #3032) so the offline signer,
// scripts/update-sign, links no network package: this package's whole import
// graph has no net, net/http or crypto/tls, and must stay that way
// (TestNoNetworkImports here and in scripts/update-sign). pkg/schema
// re-exports every exported name here (pkg/schema/updateschema.go), so the
// wire, the golden fixtures and the generated TypeScript are unchanged.
// Callers that must not link the network import this package directly.
//
// The golden fixtures stay in pkg/schema/testdata, beside every other wire
// shape's, and pkg/schema's tests exercise these types through the
// re-exports.
package updateschema
