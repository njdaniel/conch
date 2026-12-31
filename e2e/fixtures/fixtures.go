// Package fixtures holds the checked-in fixtures that the host provisions for
// automated tests (Permissions V2 B5i, issue #3153;
// docs/design/permissions-v2/03-design.md §5.0 "Fixture agent", §5.5).
//
// Input: nothing at run time; the files beside this one are embedded at
// build time. Output: their bytes, exactly as checked in. It owns the fixture
// agent's two manifests, fixture-agent-manifest.json and
// fixture-agent-voice-manifest.json, one of which `conchd agent fixture`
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

// FixtureAgentVoiceManifest is fixture-agent-voice-manifest.json as checked
// in: FixtureAgentManifest plus voice.join, and nothing else (issue #3248).
// `conchd agent fixture --voice-channel <id>` uses it instead, and adds
// voice_listen and voice_talk to the grant of that one channel.
//
//go:embed fixture-agent-voice-manifest.json
var FixtureAgentVoiceManifest []byte
