package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Typing (issue #1829). conch.typing.v1 says that a draft exists, so only the
// people who could read the message once it is sent may get one. In a channel
// of A's with ann, amy, A's agent and ola of B in it, and a net of ann and amy:
//
//   - T1: ann types a whisper to amy: amy has one frame, and nobody else has
//     any, nor another frame of any kind but a roster, which a session of the
//     run's going stale sends in its own time. (That a signal changes no
//     roster is TestTypingReachesExactlyTheAudience's.)
//   - T2: ann types to the net: the same.
//   - T3: ann types a reply in the whisper's thread: the same.
//   - T4: ann stops each of them: the same again. Who was never told of a
//     draft is not told that it ended.
//   - T5: ann types to the whole channel: ola and the agent each have exactly
//     that one frame. The hub sends in order, so whatever T1 to T4 owed them
//     would have come before it.
//
// Bob, in no channel of A's, has no such frame on any of his sockets.

// typingOf is the conch.typing.v1 frames f has carried.
func typingOf(f *feed) ([]schema.TypingV1, error) {
	var out []schema.TypingV1
	for _, fr := range f.received() {
		if !strings.Contains(string(fr), schema.TypingSchemaV1) {
			continue
		}
		var t schema.TypingV1
		if err := json.Unmarshal(fr, &t); err != nil {
			return nil, fmt.Errorf("%s: %w", f.what, err)
		}
		if err := t.Validate(); err != nil {
			return nil, fmt.Errorf("%s carried %s: %w", f.what, fr, err)
		}
		out = append(out, t)
	}
	return out, nil
}

// typingRows runs T1–T5 with bob's sockets (bsock) and sockets of its own, and
// returns how many events sockets it looked at.
func (w *world) typingRows(bsock *bSockets) (int, error) {
	ann, amy, agent, ola := w.a.people[0], w.a.people[1], w.a.agent, w.b.people[2]
	cove := w.aName("cove-typing")
	w.marks.str("A's channel name", cove)
	at := "/v1/channels/" + url.PathEscape(cove)
	var made schema.CreateChannelResponse
	if err := w.op.call(http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: cove}, &made); err != nil {
		return 0, err
	}
	for _, m := range []*member{ann, amy, agent, ola} {
		if err := w.op.call(http.MethodPut, fmt.Sprintf("%s/members/%d", at, m.id), nil, nil); err != nil {
			return 0, err
		}
	}
	// The agent may read the channel, as its manifest lets it read A's own:
	// what it is not told is for the audience alone.
	manifest := fmt.Sprintf("/v1/principals/%d/manifest", agent.id)
	var held schema.GetAgentManifestResponseV1
	if err := w.op.call(http.MethodGet, manifest, nil, &held); err != nil {
		return 0, err
	}
	grant := func(channels []schema.ChannelGrant) error {
		return w.op.call(http.MethodPut, manifest, schema.PutAgentManifestRequestV1{DisplayName: held.Manifest.DisplayName, Tier: held.Manifest.Tier,
			Capabilities: held.Manifest.Capabilities, Channels: channels}, nil)
	}
	if err := grant(append(slices.Clone(held.Manifest.Channels), schema.ChannelGrant{ChannelID: made.Channel.ID,
		Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}})); err != nil {
		return 0, err
	}
	netName := w.aName("net-typing")
	w.marks.str("A's net name", netName)
	var net schema.CreateNetResponseV1
	if err := w.op.call(http.MethodPost, at+"/nets", schema.CreateNetRequestV1{Name: netName}, &net); err != nil {
		return 0, err
	}
	for _, m := range []*member{ann, amy} {
		if err := w.op.call(http.MethodPut, fmt.Sprintf("%s/nets/%s/members/%d", at, url.PathEscape(netName), m.id),
			schema.PutNetMemberRequestV1{Role: schema.NetRoleMember}, nil); err != nil {
			return 0, err
		}
	}
	whisper := &schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{amy.id}}
	var root schema.PostMessageResponseV2
	if err := ann.api.call(http.MethodPost, "/v2/channels/"+url.PathEscape(cove)+"/messages",
		schema.PostMessageRequestV2{Body: w.aName("typing root"), Audience: whisper}, &root); err != nil {
		return 0, err
	}

	open := func(m *member) (*feed, error) {
		what := m.name + "'s events socket on " + cove
		f, r, err := dialSocket(m.api, what, "/v1/events/ws", url.Values{"channel": {cove}}, false)
		if err != nil {
			return nil, err
		}
		if f == nil {
			return nil, fmt.Errorf("%s: status %d %s", what, r.status, w.h.redact(string(r.body)))
		}
		return f, waitFor(what+" to send its roster", 30*time.Second, func() (bool, string) {
			return len(f.received()) > 0, "no frame"
		})
	}
	feeds := map[*member]*feed{}
	for _, m := range []*member{ann, amy, agent, ola} {
		f, err := open(m)
		if err != nil {
			return 0, err
		}
		feeds[m] = f
	}
	pause := func() error {
		select {
		case <-stopCtx.Done():
			return errInterrupted
		case <-time.After(ccQuiet):
			return nil
		}
	}
	if err := pause(); err != nil {
		return 0, err
	}
	// What ola and the agent have now: nothing more may come to them until
	// ann types to the whole channel.
	other := func(m *member) [][]byte {
		return slices.DeleteFunc(feeds[m].received(), func(fr []byte) bool { return bytes.Contains(fr, []byte(schema.SessionRosterSchemaV1)) })
	}
	quiet := map[*member]int{agent: len(other(agent)), ola: len(other(ola))}

	drafts := []schema.TypingRequestV1{
		{Audience: whisper},
		{Audience: &schema.Audience{Kind: schema.AudienceKindNet, NetID: net.Net.ID}},
		{ThreadRootID: root.Message.ID},
	}
	types := func(row string, req schema.TypingRequestV1) error {
		status, body, err := ann.api.do(http.MethodPost, "/v2/channels/"+url.PathEscape(cove)+"/typing", req)
		if err != nil {
			return fmt.Errorf("%s: %w", row, err)
		}
		if status != http.StatusNoContent || len(body) != 0 {
			return fmt.Errorf("%s: ann is answered %d %s, want 204 and nothing", row, status, w.h.redact(string(body)))
		}
		return nil
	}
	has := func(row string, m *member, want int) error {
		return waitFor(fmt.Sprintf("%s to carry typing frame %d (%s)", feeds[m].what, want, row), 30*time.Second, func() (bool, string) {
			got, err := typingOf(feeds[m])
			return err == nil && len(got) >= want, fmt.Sprintf("%d frames, %v", len(got), err)
		})
	}
	sent := 0
	for _, stopped := range []bool{false, true} {
		for i, req := range drafts {
			row := fmt.Sprintf("T%d", i+1)
			if stopped {
				row = "T4"
			}
			req.Stopped = stopped
			if err := types(row, req); err != nil {
				return 0, err
			}
			sent++
			if err := has(row, amy, sent); err != nil {
				return 0, err
			}
			if err := pause(); err != nil {
				return 0, err
			}
			for m, n := range quiet {
				if got := other(m); len(got) != n {
					return 0, fmt.Errorf("%s: %s carried %d frames, had %d: %s", row, feeds[m].what, len(got), n, w.h.redact(string(got[len(got)-1])))
				}
			}
		}
	}
	if err := types("T5", schema.TypingRequestV1{}); err != nil {
		return 0, err
	}
	for _, m := range []*member{agent, ola} {
		if err := has("T5", m, 1); err != nil {
			return 0, err
		}
		got, err := typingOf(feeds[m])
		if err != nil {
			return 0, err
		}
		if len(got) != 1 || got[0].PrincipalID != ann.id || got[0].ChannelID != made.Channel.ID || got[0].ThreadRootID != 0 || got[0].ExpiresInMS <= 0 {
			return 0, fmt.Errorf("T5: %s carried %+v, want ann's to the channel alone", feeds[m].what, got)
		}
	}
	if got, err := typingOf(feeds[ann]); err != nil {
		return 0, err
	} else if len(got) != 0 {
		return 0, fmt.Errorf("ann is told of her own typing: %+v", got)
	}
	n := len(feeds)
	for _, f := range bsock.feeds {
		if got, err := typingOf(f); err != nil {
			return 0, err
		} else if len(got) != 0 {
			return 0, fmt.Errorf("%s carried %+v", f.what, got)
		}
		if strings.Contains(f.what, "/v1/events/ws") {
			n++
		}
	}
	// Everyone leaves, so that later checks find the world as it was.
	for _, m := range []*member{ann, amy, agent, ola} {
		feeds[m].close()
		if err := w.op.call(http.MethodDelete, fmt.Sprintf("%s/members/%d", at, m.id), nil, nil); err != nil {
			return 0, err
		}
	}
	return n, grant(held.Manifest.Channels)
}
