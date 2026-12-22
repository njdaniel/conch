// Package fixtures holds the checked-in fixtures that the host provisions for
// automated tests (Permissions V2 B5i, issue #3153;
// docs/design/permissions-v2/03-design.md §5.0 "Fixture agent", §5.5).
//
// Input: nothing at run time; the files beside this one are embedded at
// build time. Output: their bytes, exactly as checked in. It owns the fixture
// agent's manifest, fixture-agent-manifest.json, which `conchd agent fixture`
// writes and which every test that drives the fixture agent compares with
// the manifest the server holds.
package fixtures

import _ "embed"

// FixtureAgentManifest is fixture-agent-manifest.json as checked in: a
// conch.agent_manifest.v1 PUT body (schema.PutAgentManifestRequestV1) with
// messaging capabilities only. It lists no channel grants, because channel
// ids differ per database: `conchd agent fixture --channels` adds one grant
// per named channel, with the channel permissions its capabilities use
// (messages.read gives read, messages.post gives post). It never lists
// permissions, an admin block or voice.
//
//go:embed fixture-agent-manifest.json
var FixtureAgentManifest []byte
