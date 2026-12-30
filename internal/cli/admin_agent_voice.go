package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// agentVoiceDisclosure is what a manifest write says before it gives an agent
// voice (Permissions V2 B4c, issue #3241; docs/design/permissions-v2/
// 03-design.md §5.2 "Recording and retention are separate"): the server cannot
// stop an agent keeping what it receives.
const agentVoiceDisclosure = "This agent will hear and see everything in this channel's voice, including cameras and screen shares, and may keep it."

// addedAgentVoice spells the voice grants req holds and was does not: the
// capability voice.join and, by channel, voice_listen and voice_talk. It is
// empty when the write adds none.
func addedAgentVoice(was schema.AgentManifestV1, req schema.PutAgentManifestRequestV1) []string {
	var out []string
	if slices.Contains(req.Capabilities, schema.CapabilityVoiceJoin) && !was.Allows(schema.CapabilityVoiceJoin) {
		out = append(out, string(schema.CapabilityVoiceJoin))
	}
	for _, g := range req.Channels {
		var perms []string
		for _, p := range g.Permissions {
			if (p == schema.ChannelPermissionVoiceListen || p == schema.ChannelPermissionVoiceTalk) && !was.AllowsChannel(g.ChannelID, p) {
				perms = append(perms, string(p))
			}
		}
		if len(perms) > 0 {
			out = append(out, fmt.Sprintf("channel %d %s", g.ChannelID, strings.Join(perms, " and ")))
		}
	}
	return out
}

// confirmAgentVoice says what a voice grant means, and asks, before req is
// written as the manifest of the agent r.id. A write that adds no voice grant
// says and asks nothing, and only one that holds some reads the stored
// manifest to tell. One the server has none of, or cannot read, counts as
// holding none, so the question is asked. With --yes the sentence is shown and
// nothing is asked. Everything goes to standard error.
//
// confirmed is what the person has said yes to, nil at first. After a yes the
// stored manifest is read again, and what the write adds by then, if it is
// something else, is asked about too: somebody may have taken voice away
// while the question stood. The write carries no revision, so a change
// between this last read and the write is not seen.
func confirmAgentVoice(ctx context.Context, r *adminRun, req schema.PutAgentManifestRequestV1, confirmed []string) error {
	if len(addedAgentVoice(schema.AgentManifestV1{}, req)) == 0 {
		return nil
	}
	was, err := r.client.GetManifest(ctx, r.id)
	if err != nil {
		var se *ServerError
		if !errors.As(err, &se) || (se.Status != http.StatusNotFound && se.Status < http.StatusInternalServerError) {
			return err
		}
		was = schema.AgentManifestV1{}
	}
	added := addedAgentVoice(was, req)
	if len(added) == 0 || slices.Equal(added, confirmed) {
		return nil
	}
	if _, err := fmt.Fprintf(r.stderr, "%s\n", agentVoiceDisclosure); err != nil {
		return err
	}
	if r.opts.agentVoiceYes {
		return nil
	}
	if !r.prompt.interactive() {
		return errors.New("cli: admin manifest put: giving an agent voice needs confirmation on a terminal, or --yes for non-interactive use; nothing was written")
	}
	ok, err := r.prompt.confirm(fmt.Sprintf("Give agent %d voice (%s)?", r.id, strings.Join(added, "; ")))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("cli: admin manifest put: not confirmed; nothing was written")
	}
	return confirmAgentVoice(ctx, r, req, added)
}
