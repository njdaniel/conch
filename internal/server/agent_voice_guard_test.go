package server

import (
	"go/ast"
	"go/token"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// agentVoiceWrites finds the statements that can take voice from an agent, by
// what the rule about one reads (store.AgentVoiceIn, the holders' own
// conditions): standing, the voice switch, the cells, membership, manifests,
// sponsors, and credentials with who made them. Adding a member, lifting a
// ban or renaming somebody takes nothing and is not matched.
var agentVoiceWrites = regexp.MustCompile(`(?is)` + strings.Join([]string{
	`UPDATE\s+principals\s+SET\b.*\b(voice_allowed|role|owner|disabled_at|hidden_at|auth_generation|kind)\s*=`,
	`(UPDATE|INTO|FROM)\s+role_permissions\s*(SET|\(|WHERE\s+role\s*=\s*\?\s*$)`,
	`DELETE\s+FROM\s+(principals|channel_members|agent_manifests|agent_sponsors|credentials)\b`,
	`UPDATE\s+channel_members\s+SET\b.*\bvia\s*=`,
	`INTO\s+channel_bans\b`,
	`INTO\s+channel_voice_mutes\b`,
	`(UPDATE|INTO)\s+agent_manifests\b`,
	`UPDATE\s+agent_sponsors\b`,
	`INTO\s+agent_sponsors\b.*DO\s+UPDATE`,
	`UPDATE\s+credentials\b.*\bSET\b.*\b(revoked_at|issued_by|made_with|scope)\s*=`,
	`UPDATE\s+channels\s+SET\b.*\btemporary\s*=`,
}, "|"))

// agentVoiceHooks is every function of the store with such a statement, and
// the functions of the server that end the agent's voice after it: "+" names
// each, "-" says why none is needed.
var agentVoiceHooks = map[string]string{ // #nosec G101 -- names of functions, no credentials
	// The permissions document.
	"putPermissionsTx":   "+permissionsWritten",
	"writeMemberCellsTx": "+permissionsWritten",

	// The voice switch.
	"setVoiceAllowedTx": "+voiceAfterVoiceOff",

	// Standing: disabled, hidden, a role or an owner mark, a sponsor.
	"disablePrincipalTx":         "+principalDisabled",
	"HidePrincipal":              "+principalDisabled",
	"setRoleTx":                  "+handleSetRole",
	"pauseAgentsOfLostSponsorTx": "- the agents it pauses are disabled: disablePrincipalTx",
	"SetAgentSponsorRevoking":    "- it revokes every credential of the agent: revokeCredentialsWhereTx",
	"EnablePrincipal":            "- it gives standing back",
	"enableAgentSponsorTx":       "- it ends a pause",

	// The channel.
	// A room that closes (closeTemporaryRoomTx) goes through it too and needs
	// no check: its voice rooms are retired and their holders deleted in the
	// same transaction. #3249, which lets agents into rooms, looks again.
	"removeChannelMemberTx": "+handleDeleteChannelMember handleLeaveChannel serveChannelBan handlePutTemporaryRoom memberGone",
	"BanChannelMember":      "+serveChannelBan",
	// The route writes the agent's permission before it answers
	// (applyVoiceMute). No grant is lost, so no room is rotated, for an agent
	// as for a person: docs/design/moderation.md §12.4 accepts what is left.
	"MuteInVoice":         "- a moderator's mute takes no right, only the microphone until it is lifted",
	"CreateTemporaryRoom": "- the room is made in the same transaction: nobody is in it",

	// The manifest, written directly or by the apply of a scope request.
	"writeManifestTx": "+afterManifestWrite",

	// The credential itself.
	"revokeCredential":         "+credentialRevoked",
	"RotateCredential":         "+credentialRevoked",
	"revokeCredentialsWhereTx": "+credentialRevoked voicePrincipalLostAccess",
	"RevokeIssued":             "+credentialRevoked",
	"bumpAuthGenerationTx":     "+voicePrincipalLostAccess",

	// A person's own sign-in, which an agent does not have. Who made an
	// agent's credential stays on record when their sign-in ends.
	"EnrollPassword":          "- a person's setup credential",
	"RedeemSetupToken":        "- a person's setup credential",
	"endSetupCredentialTx":    "- a person's setup credential",
	"rotateSessionTx":         "- a person's sign-in",
	"revokeMatchingTx":        "- the host changes the server's mode, before it serves",
	"revokeLiveCredentialsTx": "- the host bootstraps the first operator",

	// Migrations and first starts: nobody is in voice.
	"backfillIssuedBy":           "- a migration",
	"backfillMembershipVia":      "- a migration",
	"freezePermissions":          "- a migration",
	"initializePermissions":      "- a new database",
	"migrateToCommunity":         "- a migration",
	"pinCameraOff":               "- a migration",
	"pinTemporaryRoomsWithVoice": "- a migration",
	"reassignOverCeilingAgents":  "- a migration",
}

// voiceHookCalls are the calls that run the holder check before a change is
// answered.
var voiceHookCalls = []string{
	"agentVoiceMoved", "voiceMemberRemoved", "voicePrincipalLostAccess", "voiceCredentialRevoked", "voiceEnforceHolders", "memberGone",
}

// TestEveryWriterOfAnAgentsVoiceHasItsHook pins the list of issue #3243: what
// can take voice from an agent, or from somebody behind its credential, is
// followed by the holder check. A new writer fails it until somebody has said
// here which hook runs after it, and a hook that is taken out fails it too.
func TestEveryWriterOfAnAgentsVoiceHasItsHook(t *testing.T) {
	writers := map[string]bool{}
	calls := map[string]map[string]bool{}
	authoritySources(t, func(_ *token.FileSet, rel string, file *ast.File) {
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := fd.Name.Name
			ast.Inspect(fd, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if text, err := strconv.Unquote(n.Value); n.Kind == token.STRING && err == nil && strings.HasPrefix(rel, "store/") && agentVoiceWrites.MatchString(text) {
						writers[name] = true
					}
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok && !strings.HasPrefix(rel, "store/") {
						if calls[name] == nil {
							calls[name] = map[string]bool{}
						}
						calls[name][sel.Sel.Name] = true
					}
				}
				return true
			})
		}
	})
	for _, name := range slices.Sorted(maps.Keys(writers)) {
		if _, ok := agentVoiceHooks[name]; !ok {
			t.Errorf("store function %s can take voice from an agent: run the holder check after it (agentVoiceMoved) and list it here", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(agentVoiceHooks)) {
		if !writers[name] {
			t.Errorf("%s is listed and writes nothing an agent's voice rests on", name)
		}
		hooks, ok := strings.CutPrefix(agentVoiceHooks[name], "+")
		if !ok {
			continue
		}
		for hook := range strings.FieldsSeq(hooks) {
			if !slices.ContainsFunc(voiceHookCalls, func(c string) bool { return calls[hook][c] }) {
				t.Errorf("%s, after %s, does not run the holder check", hook, name)
			}
		}
	}
}
