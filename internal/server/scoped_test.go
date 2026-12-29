package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The messages, in the order they are posted. Channel-wide messages ("w…") are
// interleaved with scoped ones so that every reader's expected set is a proper,
// non-contiguous subset.
const (
	msgW1       = "w1"       // channel-wide, by olga
	msgNet1     = "net1"     // net1, by ann
	msgW3       = "w3"       // channel-wide, by ann
	msgNet2     = "net2"     // net2, by nina
	msgW5       = "w5"       // channel-wide, by wes
	msgWhisper1 = "whisper1" // ann to wes and arlo
	msgW7       = "w7"       // channel-wide, by ann
	msgWhisper2 = "whisper2" // ann to aria
	msgW9       = "w9"       // channel-wide, by olga: the sentinel every socket receives last
)

// scopedAuthors is who posts each message of the corpus (postScopedCorpus).
var scopedAuthors = map[string]string{
	msgW1: "olga", msgNet1: "ann", msgW3: "ann", msgNet2: "nina", msgW5: "wes",
	msgWhisper1: "ann", msgW7: "ann", msgWhisper2: "ann", msgW9: "olga",
}

// labelOf is the corpus label of message id.
func labelOf(ids map[string]int64, id int64) string {
	for l, v := range ids {
		if v == id {
			return l
		}
	}
	return ""
}

var wideMessages = []string{msgW1, msgW3, msgW5, msgW7, msgW9}

// postScopedCorpus posts the messages above through the real v2 REST handler
// and returns label -> id. Each scoped body contains its label, so a leaked
// body is recognisable in a response.
func (f *scopedFixture) postScopedCorpus(t *testing.T) map[string]int64 {
	t.Helper()
	ids := map[string]int64{}
	post := func(label, who, audience string) {
		body := fmt.Sprintf(`{"body":"SECRET-%s"`, label)
		if audience != "" {
			body += "," + audience
		}
		ids[label] = f.mustPost(t, who, body+"}")
	}
	post(msgW1, "olga", "")
	post(msgNet1, "ann", netAudience(f.net1.ID))
	post(msgW3, "ann", "")
	post(msgNet2, "nina", netAudience(f.net2.ID))
	post(msgW5, "wes", "")
	post(msgWhisper1, "ann", whisperAudience(f.p("wes").ID, f.p("arlo").ID))
	post(msgW7, "ann", "")
	post(msgWhisper2, "ann", whisperAudience(f.p("aria").ID))
	post(msgW9, "olga", "")
	return ids
}

type readAccess string

const (
	readOK        readAccess = "ok"
	readNotFound  readAccess = "not found"
	readForbidden readAccess = "forbidden"
	readUnauth    readAccess = "unauthenticated"
)

// scopedReaders is the table of readers. v2 is what a reader that is allowed
// to read sees on a v2 path; every other path shows channel-wide messages only.
var scopedReaders = []struct {
	name   string
	who    string // key in the fixture, "" for no credential
	access readAccess
	agent  bool
	v2     []string
}{
	{"author of a net message and two whispers", "ann", readOK, false,
		[]string{msgW1, msgNet1, msgW3, msgW5, msgWhisper1, msgW7, msgWhisper2, msgW9}},
	{"net member on two nets", "nina", readOK, false,
		[]string{msgW1, msgNet1, msgW3, msgNet2, msgW5, msgW7, msgW9}},
	{"net monitor", "mona", readOK, false,
		[]string{msgW1, msgNet1, msgW3, msgW5, msgW7, msgW9}},
	{"whisper target and second net member", "wes", readOK, false,
		[]string{msgW1, msgW3, msgNet2, msgW5, msgWhisper1, msgW7, msgW9}},
	{"channel member outside every audience", "olga", readOK, false,
		[]string{msgW1, msgW3, msgW5, msgW7, msgW9}},
	{"operator outside every audience", "root", readOK, false,
		[]string{msgW1, msgW3, msgW5, msgW7, msgW9}},
	{"agent in two audiences with the read grant", "aria", readOK, true,
		[]string{msgW1, msgNet1, msgW3, msgW5, msgW7, msgWhisper2, msgW9}},
	{"agent in an audience without the read grant", "arlo", readForbidden, true, nil},
	{"agent outside the channel", "nomad", readNotFound, true, nil},
	{"human outside the channel", "nora", readNotFound, false, nil},
	{"disabled principal who was a recipient", "dina", readUnauth, false, nil},
	{"unauthenticated", "", readUnauth, false, nil},
}

var readStatus = map[readAccess]int{readOK: http.StatusOK, readNotFound: http.StatusNotFound, readForbidden: http.StatusForbidden, readUnauth: http.StatusUnauthorized}

// scopedReadPaths names every way a client can read channel messages. Each has a row
// in the table below. A new read path must be added to this list AND to
// TestScopedMessagesExactSets; TestEveryMessageReadPathIsInTheLeakTest fails
// until it is.
var scopedReadPaths = []string{
	"GET /v0/channels/{channel}/messages",
	"GET /v1/channels/{channel}/messages",
	"GET /v2/channels/{channel}/messages",
	"GET /v2/channels/{channel}/messages/search",
	// The pending-notification feed (issue #1713) reads messages across
	// channels, for a person, as a v2 reader; its column is below.
	"GET /v1/notifications/pending",
	"GET /v2/notifications/pending",
	"GET /v0/ws",
	"GET /v1/ws",
	"GET /v2/ws",
	"mcp read_channel",
}

func (f *scopedFixture) labelsToIDs(t *testing.T, ids map[string]int64, labels []string) []int64 {
	t.Helper()
	out := make([]int64, 0, len(labels))
	for _, l := range labels {
		id, ok := ids[l]
		if !ok {
			t.Fatalf("unknown message label %q", l)
		}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TestScopedMessagesExactSets is the leak test. For every reader and every
// path by which channel messages can be read, it asserts the exact set of message ids
// received: not "contains", not "excludes the secret". v0 and v1 readers see
// channel-wide messages only; v2 readers and agents reading over MCP (which
// speaks the v2 envelope, issue #117) also see scoped messages, and only the
// ones they are a recipient of. Operators get no exemption.
//
// Each new way to read channel messages adds a column here and to
// scopedReadPaths. Sockets are opened before the corpus is posted, since a
// socket carries live traffic only; the last message, a channel-wide one,
// ends each read.
func TestScopedMessagesExactSets(t *testing.T) {
	f := newScopedFixture(t)
	secrets := map[string]string{}
	for _, l := range []string{msgNet1, msgNet2, msgWhisper1, msgWhisper2} {
		secrets[l] = "SECRET-" + l
	}

	// Sockets of the readers who can connect, opened before anything is posted.
	type sockets struct{ v0, v1, v2 *socket }
	open := map[string]sockets{}
	for _, r := range scopedReaders {
		if r.access != readOK {
			continue
		}
		tok := f.p(r.who).token
		open[r.who] = sockets{
			v0: openSocket(t, f.base, "/v0/ws?channel=ops", tok),
			v1: openSocket(t, f.base, "/v1/ws?channel=ops", tok),
			v2: openSocket(t, f.base, "/v2/ws?channel=ops", tok),
		}
		for _, s := range []*socket{open[r.who].v0, open[r.who].v1, open[r.who].v2} {
			if s.status != http.StatusSwitchingProtocols {
				t.Fatalf("%s could not connect: %d %s", r.who, s.status, s.body)
			}
		}
	}

	// Every person who can read the channel asks for everything with its
	// text, so that a leaked message would be in the answer with its body
	// (issue #1713): policy all, preview on.
	for _, r := range scopedReaders {
		if r.who != "" && !r.agent && (r.access == readOK || r.access == readNotFound) {
			if res := f.callREST(t, "PUT", "/v1/notifications/preferences", f.p(r.who).token, `{"policy":"all","muted":[],"preview":true}`); res.status != http.StatusOK {
				t.Fatalf("%s: PUT preferences = %d %s", r.who, res.status, res.body)
			}
		}
	}
	ids := f.postScopedCorpus(t)
	// dina received the net1 message and is disabled afterwards: her rows and
	// seat stay, her credentials are revoked.
	if _, err := f.srv.store.DisablePrincipal(context.Background(), "system", f.p("dina").ID); err != nil {
		t.Fatal(err)
	}
	sentinel := ids[msgW9]
	wide := f.labelsToIDs(t, ids, wideMessages)

	wantFor := func(r int, v2 bool) []int64 {
		if scopedReaders[r].access != readOK {
			return nil
		}
		if v2 {
			return f.labelsToIDs(t, ids, scopedReaders[r].v2)
		}
		return wide
	}
	noSecrets := func(t *testing.T, label, raw string, visible []int64) {
		t.Helper()
		allowed := map[string]bool{}
		for l, id := range ids {
			for _, v := range visible {
				if v == id {
					allowed[l] = true
				}
			}
		}
		for l, s := range secrets {
			if !allowed[l] && strings.Contains(raw, s) {
				t.Errorf("%s leaked the body of %s: %s", label, l, raw)
			}
		}
	}

	for ri, r := range scopedReaders {
		tok := ""
		if r.who != "" {
			tok = f.p(r.who).token
		}
		for _, version := range []string{"v0", "v1", "v2"} {
			v2 := version == "v2"
			t.Run(r.name+"/GET "+version+" list", func(t *testing.T) {
				got := f.callREST(t, "GET", "/"+version+"/channels/ops/messages?limit=100", tok, "")
				if got.status != readStatus[r.access] {
					t.Fatalf("status = %d, want %d; body %s", got.status, readStatus[r.access], got.body)
				}
				if r.access != readOK {
					return
				}
				gotIDs, _ := listIDs(t, got.body)
				if want := wantFor(ri, v2); !reflect.DeepEqual(gotIDs, want) {
					t.Errorf("ids = %v, want %v", gotIDs, want)
				}
				noSecrets(t, "list", got.body, wantFor(ri, v2))
				if !v2 && strings.Contains(got.body, `"audience"`) {
					t.Errorf("a %s list mentions an audience: %s", version, got.body)
				}
				if strings.Contains(got.body, "recipient") {
					t.Errorf("list mentions recipients: %s", got.body)
				}
			})
			t.Run(r.name+"/GET "+version+" ws", func(t *testing.T) {
				if r.access != readOK {
					got := openSocket(t, f.base, "/"+version+"/ws?channel=ops", tok)
					if got.status != readStatus[r.access] {
						t.Fatalf("status = %d, want %d; body %s", got.status, readStatus[r.access], got.body)
					}
					return
				}
				s := map[string]*socket{"v0": open[r.who].v0, "v1": open[r.who].v1, "v2": open[r.who].v2}[version]
				frames := s.readUntil(t, sentinel)
				if got, want := idsOf(t, frames), wantFor(ri, v2); !reflect.DeepEqual(got, want) {
					t.Errorf("ids = %v, want %v", got, want)
				}
				for _, raw := range frames {
					noSecrets(t, "socket", string(raw), wantFor(ri, v2))
					if strings.Contains(string(raw), "recipient") {
						t.Errorf("frame mentions recipients: %s", raw)
					}
					if !v2 && bytes.Contains(raw, []byte(`"audience"`)) {
						t.Errorf("a %s frame mentions an audience: %s", version, raw)
					}
				}
			})
		}
		// Search (issue #22) reads messages too. Every body here contains the
		// word "secret", so a search shows exactly what the v2 list shows, newest
		// first, and the same refusals.
		t.Run(r.name+"/GET v2 search", func(t *testing.T) {
			got := f.callREST(t, "GET", "/v2/channels/ops/messages/search?q=secret&limit=100", tok, "")
			if got.status != readStatus[r.access] {
				t.Fatalf("status = %d, want %d; body %s", got.status, readStatus[r.access], got.body)
			}
			if r.access != readOK {
				return
			}
			want := wantFor(ri, true)
			gotIDs, _ := listIDs(t, got.body)
			for i, j := 0, len(want)-1; i < j; i, j = i+1, j-1 {
				want[i], want[j] = want[j], want[i]
			}
			if !reflect.DeepEqual(gotIDs, want) {
				t.Errorf("ids = %v, want %v", gotIDs, want)
			}
			noSecrets(t, "search", got.body, want)
			if strings.Contains(got.body, "recipient") {
				t.Errorf("search mentions recipients: %s", got.body)
			}
		})
		// The pending feed (issue #1713) is a v2 read of every channel the
		// reader is in, minus their own posts. People get exactly their v2
		// set; an agent is refused; a person outside the channel has no
		// channel to read and gets an empty feed; the disabled and the
		// unauthenticated get 401.
		for _, path := range []string{"/v1/notifications/pending", "/v2/notifications/pending"} {
			t.Run(r.name+"/GET "+path, func(t *testing.T) {
				got := f.callREST(t, "GET", path, tok, "")
				wantStatus := http.StatusOK
				switch {
				case r.agent && r.access != readUnauth:
					wantStatus = http.StatusForbidden
				case r.access == readUnauth:
					wantStatus = http.StatusUnauthorized
				}
				if got.status != wantStatus {
					t.Fatalf("status = %d, want %d; body %s", got.status, wantStatus, got.body)
				}
				if wantStatus != http.StatusOK {
					noSecrets(t, "pending", got.body, nil)
					return
				}
				gotIDs := []int64{}
				var more bool
				if path == "/v1/notifications/pending" {
					var page schema.ListPendingNotificationsResponseV1
					decodeStrict(t, got.body, &page)
					if err := page.Validate(); err != nil {
						t.Errorf("the page is not valid: %v", err)
					}
					for _, summary := range page.Summaries {
						gotIDs = append(gotIDs, summary.MessageID)
					}
					more = page.More
				} else {
					var page schema.ListPendingNotificationsResponseV2
					decodeStrict(t, got.body, &page)
					if err := page.Validate(); err != nil {
						t.Errorf("the page is not valid: %v", err)
					}
					for _, summary := range page.Summaries {
						if summary.Context.Kind != schema.MessageContextChannel {
							t.Errorf("unexpected context %+v", summary.Context)
						}
						gotIDs = append(gotIDs, summary.MessageID)
					}
					more = page.More
				}
				want := []int64{}
				for _, id := range wantFor(ri, true) {
					if scopedAuthors[labelOf(ids, id)] != r.who {
						want = append(want, id)
					}
				}
				if !reflect.DeepEqual(gotIDs, want) {
					t.Errorf("ids = %v, want %v", gotIDs, want)
				}
				noSecrets(t, "pending", got.body, want)
				if strings.Contains(got.body, "recipient") {
					t.Errorf("pending mentions recipients: %s", got.body)
				}
				if more {
					t.Errorf("more is set on a feed of %d", len(gotIDs))
				}
			})
		}
		t.Run(r.name+"/mcp read_channel", func(t *testing.T) {
			status, code, got, raw := f.mcpReadChannel(t, tok, map[string]any{"channel": "ops", "limit": 100})
			// MCP is the agent front end: humans, the disabled and the
			// unauthenticated are refused at the door.
			wantStatus, wantCode := http.StatusOK, ""
			var want []int64
			switch {
			case !r.agent:
				wantStatus = http.StatusUnauthorized
			case r.access == readForbidden:
				wantCode = "forbidden"
			case r.access == readNotFound:
				wantCode = "channel_not_found"
			default:
				want = wantFor(ri, true) // the MCP read is a v2 reader
			}
			if status != wantStatus || code != wantCode {
				t.Fatalf("status = %d code = %q, want %d %q", status, code, wantStatus, wantCode)
			}
			// Whatever the answer, it carries no body the reader may not see.
			noSecrets(t, "mcp read_channel", raw, want)
			if strings.Contains(raw, "recipient") {
				t.Errorf("read_channel mentions recipients: %s", raw)
			}
			if wantStatus == http.StatusOK && wantCode == "" && !reflect.DeepEqual(got, want) {
				t.Errorf("ids = %v, want %v", got, want)
			}
		})
	}
}

// Every route or MCP tool that reads channel message content must be covered
// by TestScopedMessagesExactSets. Adding one without extending that test
// fails here.
func TestEveryMessageReadPathIsInTheLeakTest(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	covered := map[string]bool{}
	for _, p := range scopedReadPaths {
		covered[p] = true
	}
	// The reaction reads (issue #765) carry counts, emoji and reactor ids of a
	// message, never its body, and only for a message the reader can see; they
	// have their own leak tests (reactions_test.go) and rows in the isolation
	// matrix. Exactly these three patterns are exempt: a new route whose path
	// merely mentions reactions is held to the rule like any other.
	reactionReads := map[string]bool{
		"GET /v2/channels/{channel}/messages/{message_id}/reactions":         true,
		"GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}": true,
		"GET /v2/channels/{channel}/reactions":                               true,
	}
	// The revision read (issue #845) answers earlier versions of one message
	// to its author alone; a reader's set is "my own messages I can still
	// see", not the channel's visible set. TestMessageRevisionsExactSets
	// (message_edit_test.go) asks it for every reader of this fixture and
	// every message of the corpus, and the isolation matrix has its rows.
	reactionReads["GET /v2/channels/{channel}/messages/{message_id}/revisions"] = true
	// The bot context (issue #2926, server-chatbots.md §2.2(4)) answers a
	// server bot only: every reader of this fixture is refused it before any
	// lookup. A bot's set, "visible to the bot and the trigger's author, in
	// the trigger's scope", is pinned by TestBotContextScopes
	// (bot_contract_test.go), and the isolation matrix has its rows.
	reactionReads["GET /v2/channels/{channel}/messages/{message_id}/context"] = true
	// The read of a closed temporary room (issue #3236) answers a moderator who
	// was not in it, about a channel this fixture has none of: a live one is
	// refused. Its set, the channel-wide messages and no scoped one, is pinned
	// by TestClosedRoomIsReadOnlyByModerators (temporary_room_close_test.go).
	reactionReads["GET /v1/temporary-rooms/{id}/messages"] = true
	for _, rt := range f.srv.routes {
		// The voice presence socket (issue #127) ends in /ws but carries
		// presence documents, never messages; it has its own leak-table row
		// in TestChannelContentLeak. The occupancy socket (issue #596)
		// carries counts, never messages, and names no channel to leak; its
		// isolation tests are in voice_occupancy_test.go. The per-person
		// stream (issue #2040) carries a person's own DM frames, which are
		// not channel messages and have no channel scope to leak; it can
		// never carry a channel frame, and its tests are in
		// person_stream_test.go (TestPersonStreamNeverCarriesAChannelFrame).
		// DM history has its own pair-visibility and channel-isolation tests
		// (TestDMMessageRouteAccess and TestDMMessageSendAndHistory).
		if rt.pattern == "GET /v1/dms/{conversation}/messages" {
			continue
		}
		isRead := strings.HasPrefix(rt.pattern, "GET ") && !reactionReads[rt.pattern] && rt.pattern != "GET /v1/voice/ws" && rt.pattern != "GET /v1/voice/occupancy/ws" && rt.pattern != "GET /v1/events/ws" && rt.pattern != "GET /v1/events/person/ws" &&
			(strings.Contains(rt.pattern, "/messages") || strings.HasSuffix(rt.pattern, "/ws") || strings.HasSuffix(rt.pattern, "/notifications/pending"))
		if isRead && !covered[rt.pattern] {
			t.Errorf("route %q reads messages but is not in scopedReadPaths and TestScopedMessagesExactSets: add a column there", rt.pattern)
		}
	}
	for _, p := range scopedReadPaths {
		if strings.HasPrefix(p, "mcp ") {
			continue
		}
		found := false
		for _, rt := range f.srv.routes {
			found = found || rt.pattern == p
		}
		if !found {
			t.Errorf("scopedReadPaths lists %q, which is not a route", p)
		}
	}
	// MCP tools: each is either a message reader (and in the table) or declared
	// not to return message content.
	notMessageContent := map[string]string{
		"post_message":     "returns only the message the caller just stored, of whose audience it is the author",
		"request_approval": "approvals carry no channel messages",
		"check_decision":   "approvals carry no channel messages",
		"await_decision":   "approvals carry no channel messages",
		// The session and run tools (#267) act on the caller's own sessions
		// and runs. A run names the message it answers by id only, and is
		// shown only under the run rule (store.RunVisible), which is the
		// message's own audience.
		"register_session":   "returns the caller's own session",
		"heartbeat":          "returns the caller's own session",
		"end_session":        "returns nothing",
		"start_run":          "returns the caller's own run, which carries a message id and no message content",
		"update_run":         "returns the caller's own run, which carries a message id and no message content",
		"post_activity":      "returns the activity entry the caller just stored",
		"poll_interventions": "returns interventions on the caller's own runs; a person's instruction to the run, not a channel message",
		"ack_intervention":   "returns an intervention on the caller's own run",
		// Reactions (issue #765) carry counts, emoji and reactor ids, never a
		// message body, and only for a message the caller can see by the one
		// visibility condition; TestReactionsLeakNothing and the isolation
		// matrix (e2e/isolation) hold them to it.
		"set_reaction":    "returns the reaction summary of a message the caller can see: counts and emoji, no body",
		"remove_reaction": "returns the reaction summary of a message the caller can see: counts and emoji, no body",
		"read_reactions":  "returns reaction summaries of messages the caller can see: counts and emoji, no body",
		"list_reactors":   "returns who reacted to a message the caller can see: ids and emoji, no body",
		// The admin door (#1326, #1331) answers with the catalog, an approval
		// of the door's own, or the dispatched admin route's answer (members,
		// channels, credentials, invites, reports, audit rows); none of the
		// catalog's routes reads messages (admin_actions.go).
		"describe_admin_actions": "returns the admin catalog as it applies to the caller",
		"submit_admin_action":    "returns the door's approval or an admin route's answer, none of which reads messages",
		"run_approved_action":    "returns an admin route's answer, none of which reads messages",
	}
	for tool := range schema.MCPToolCapabilities() {
		if tool == "read_channel" {
			if !covered["mcp read_channel"] {
				t.Error("read_channel is not in scopedReadPaths")
			}
			continue
		}
		if notMessageContent[tool] == "" {
			t.Errorf("MCP tool %q is new: if it returns message content add it to TestScopedMessagesExactSets, otherwise declare it here", tool)
		}
	}
}

// post rules ---------------------------------------------------------------

func TestScopedPostRules(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	archived := f.net(t, "old")
	f.seat(t, "old", "ann", schema.NetRoleMember)
	if _, err := f.srv.store.ArchiveNet(ctx, "system", f.ops.ID, "old"); err != nil {
		t.Fatal(err)
	}
	// What the same caller sees for a net that does not exist at all: the
	// not-on-net answer must be byte-identical.
	unknown := f.postV2(t, "olga", `{"body":"x",`+netAudience(9999)+`}`)
	if unknown.status != http.StatusNotFound {
		t.Fatalf("unknown net = %d %s", unknown.status, unknown.body)
	}
	other, err := f.srv.store.CreateChannel(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	foreignNet, err := f.srv.store.CreateNet(ctx, "system", other.ID, "foreign", f.root.ID)
	if err != nil {
		t.Fatal(err)
	}

	// A scoped post by someone outside the channel is as blind as any other
	// access to it: the net is never looked at before membership, so the answer
	// is byte-identical to the one for a channel that does not exist.
	for _, who := range []string{"nora", "nomad"} {
		for _, aud := range []string{netAudience(f.net1.ID), whisperAudience(f.p("wes").ID)} {
			body := `{"body":"x",` + aud + `}`
			got := f.callREST(t, "POST", "/v2/channels/ops/messages", f.p(who).token, body)
			want := f.callREST(t, "POST", "/v2/channels/nosuch/messages", f.p(who).token, body)
			if got != want || got.status != http.StatusNotFound {
				t.Errorf("%s scoped post to a channel they are not in = %+v, want the unknown-channel response %+v", who, got, want)
			}
		}
	}

	// Watchers on the hub: nobody may hear about a refused post.
	watch := map[string]*hubWatch{}
	for _, name := range []string{"nina", "mona", "wes", "olga"} {
		watch[name] = newHubWatch(f, f.p(name).ID)
	}

	tests := []struct {
		name     string
		who      string
		body     string
		status   int
		code     string
		identity *wireResult // must be byte-identical to this response
	}{
		{"member posts to its net", "ann", `{"body":"x",` + netAudience(f.net1.ID) + `}`, http.StatusCreated, "", nil},
		{"monitor posting to its net", "mona", `{"body":"x",` + netAudience(f.net1.ID) + `}`, http.StatusForbidden, "forbidden", nil},
		{"caller not on the net", "olga", `{"body":"x",` + netAudience(f.net1.ID) + `}`, http.StatusNotFound, "net_not_found", &unknown},
		{"unknown net", "olga", `{"body":"x",` + netAudience(9999) + `}`, http.StatusNotFound, "net_not_found", &unknown},
		{"archived net, by a former member", "ann", `{"body":"x",` + netAudience(archived.ID) + `}`, http.StatusNotFound, "net_not_found", &unknown},
		{"net of another channel", "ann", `{"body":"x",` + netAudience(foreignNet.ID) + `}`, http.StatusNotFound, "net_not_found", &unknown},
		{"whisper to a channel member", "olga", `{"body":"x",` + whisperAudience(f.p("wes").ID) + `}`, http.StatusCreated, "", nil},
		{"whisper to someone outside the channel", "olga", `{"body":"x",` + whisperAudience(f.p("nora").ID) + `}`, http.StatusBadRequest, "invalid_audience", nil},
		{"whisper to an unknown principal", "olga", `{"body":"x",` + whisperAudience(99999) + `}`, http.StatusBadRequest, "invalid_audience", nil},
		{"whisper to nobody but oneself", "olga", `{"body":"x",` + whisperAudience(f.p("olga").ID) + `}`, http.StatusBadRequest, "invalid_audience", nil},
		{"whisper to nobody", "olga", `{"body":"x","audience":{"kind":"principals","principal_ids":[]}}`, http.StatusBadRequest, "invalid_audience", nil},
		{"unknown audience kind", "olga", `{"body":"x","audience":{"kind":"channel"}}`, http.StatusBadRequest, "invalid_audience", nil},
		{"net audience carrying principals", "ann", fmt.Sprintf(`{"body":"x","audience":{"kind":"net","net_id":%d,"principal_ids":[2]}}`, f.net1.ID), http.StatusBadRequest, "invalid_audience", nil},
		{"empty body", "ann", `{"body":"",` + netAudience(f.net1.ID) + `}`, http.StatusBadRequest, "invalid_request", nil},
		{"whitespace body", "ann", `{"body":"   ",` + netAudience(f.net1.ID) + `}`, http.StatusBadRequest, "invalid_request", nil},
		{"author of someone else", "ann", fmt.Sprintf(`{"author_id":%d,"body":"x",%s}`, f.p("nina").ID, netAudience(f.net1.ID)), http.StatusForbidden, "author_mismatch", nil},
		{"not in the channel", "nora", `{"body":"x",` + whisperAudience(f.p("wes").ID) + `}`, http.StatusNotFound, "channel_not_found", nil},
		{"unauthenticated", "", `{"body":"x",` + netAudience(f.net1.ID) + `}`, http.StatusUnauthorized, "unauthenticated", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs, scoped, posts := f.messageCount(t), f.auditCount(t, store.AuditMessageScoped), f.auditCount(t, "message.post")
			for _, w := range watch {
				w.drain()
			}
			got := f.postV2(t, tt.who, tt.body)
			if got.status != tt.status {
				t.Fatalf("status = %d, want %d; body %s", got.status, tt.status, got.body)
			}
			if tt.code != "" {
				var e schema.Error
				if err := json.Unmarshal([]byte(got.body), &e); err != nil || e.Code != tt.code {
					t.Errorf("error body %q, want code %q", got.body, tt.code)
				}
			}
			if tt.identity != nil && got != *tt.identity {
				t.Errorf("response differs from the unknown-net response:\n got  %+v\n want %+v", got, *tt.identity)
			}
			refused := tt.status >= 400
			wantMsgs, wantScoped, wantPosts := msgs, scoped, posts
			if !refused {
				wantMsgs, wantScoped, wantPosts = msgs+1, scoped+1, posts+1
			}
			if n := f.messageCount(t); n != wantMsgs {
				t.Errorf("messages stored = %d, want %d", n, wantMsgs)
			}
			if n := f.auditCount(t, store.AuditMessageScoped); n != wantScoped {
				t.Errorf("message_scoped events = %d, want %d", n, wantScoped)
			}
			if n := f.auditCount(t, "message.post"); n != wantPosts {
				t.Errorf("message.post events = %d, want %d", n, wantPosts)
			}
			if refused {
				for name, w := range watch {
					if got := w.drain(); got != 0 {
						t.Errorf("a refused post was fanned out to %s (%d frames)", name, got)
					}
				}
			}
		})
	}
	if seen := f.rec.seen(); len(seen) != 0 {
		t.Errorf("scoped posts reached the Broadcaster seam: %v", seen)
	}
}

// hubWatch is a v2, a v1 and a v0 hub subscription for one principal, to see
// what a post fans out.
type hubWatch struct {
	v2 interface {
		Messages() <-chan schema.MessageV2
	}
	v1 interface {
		Messages() <-chan schema.MessageV1
	}
	v0 interface {
		Messages() <-chan schema.MessageV0
	}
}

func newHubWatch(f *scopedFixture, principal int64) *hubWatch {
	return &hubWatch{
		v2: f.srv.hub.SubscribeV2(f.ops.ID, principal, 0, 16),
		v1: f.srv.hub.SubscribeV1(f.ops.ID, principal, 0, 16),
		v0: f.srv.hub.Subscribe(f.ops.ID, principal, 0, 16),
	}
}

// drain discards and counts everything buffered on all three subscriptions.
func (w *hubWatch) drain() int {
	n := 0
	for {
		select {
		case <-w.v2.Messages():
			n++
		case <-w.v1.Messages():
			n++
		case <-w.v0.Messages():
			n++
		default:
			return n
		}
	}
}

// A scoped post is delivered to its recipients' v2 sockets only: never to a v0
// or v1 subscription, never to the Broadcaster tap, and not to a v2 subscriber
// who is not a recipient.
func TestScopedPostFanOutAndResponse(t *testing.T) {
	f := newScopedFixture(t)
	names := []string{"ann", "nina", "mona", "wes", "olga", "aria"}
	watch := map[string]*hubWatch{}
	for _, n := range names {
		watch[n] = newHubWatch(f, f.p(n).ID)
	}
	tests := []struct {
		name string
		who  string
		body string
		aud  *schema.Audience
		got  []string // who receives it on v2
	}{
		{"net post", "ann", `{"body":"hello net",` + netAudience(f.net1.ID) + `}`,
			&schema.Audience{Kind: schema.AudienceKindNet, NetID: f.net1.ID}, []string{"ann", "nina", "mona", "aria"}},
		{"whisper, unordered with a duplicate-free list", "olga", `{"body":"psst",` + whisperAudience(f.p("wes").ID, f.p("ann").ID) + `}`,
			&schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: sortedIDs(f.p("ann").ID, f.p("wes").ID, f.p("olga").ID)}, []string{"ann", "wes", "olga"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := f.postV2(t, tt.who, tt.body)
			if res.status != http.StatusCreated {
				t.Fatalf("post = %d %s", res.status, res.body)
			}
			var resp schema.PostMessageResponseV2
			if err := json.Unmarshal([]byte(res.body), &resp); err != nil {
				t.Fatal(err)
			}
			if err := resp.Message.Validate(); err != nil {
				t.Errorf("response is not a valid MessageV2: %v", err)
			}
			if !reflect.DeepEqual(resp.Message.Audience, tt.aud) {
				t.Errorf("audience = %+v, want %+v", resp.Message.Audience, tt.aud)
			}
			if resp.Message.AuthorID != f.p(tt.who).ID {
				t.Errorf("author = %d", resp.Message.AuthorID)
			}
			if strings.Contains(res.body, "recipient") {
				t.Errorf("response mentions recipients: %s", res.body)
			}
			want := map[string]bool{}
			for _, n := range tt.got {
				want[n] = true
			}
			for _, n := range names {
				w := watch[n]
				var v2 []int64
				for done := false; !done; {
					select {
					case m := <-w.v2.Messages():
						v2 = append(v2, m.ID)
						raw, _ := json.Marshal(m)
						if strings.Contains(string(raw), "recipient") {
							t.Errorf("frame mentions recipients: %s", raw)
						}
					default:
						done = true
					}
				}
				if want[n] != (len(v2) == 1) || len(v2) > 1 {
					t.Errorf("%s received %v on v2, want delivered=%v", n, v2, want[n])
				}
				if len(w.v1.Messages()) != 0 || len(w.v0.Messages()) != 0 {
					t.Errorf("%s received a scoped message on a v0 or v1 subscription", n)
				}
			}
			if seen := f.rec.seen(); len(seen) != 0 {
				t.Errorf("Broadcaster tap saw %v", seen)
			}
		})
	}

	// A channel-wide v2 post reaches every v0, v1 and v2 subscriber once.
	if res := f.postV2(t, "olga", `{"body":"hello all"}`); res.status != http.StatusCreated {
		t.Fatalf("channel-wide v2 post = %d %s", res.status, res.body)
	}
	for _, n := range names {
		w := watch[n]
		if len(w.v2.Messages()) != 1 || len(w.v1.Messages()) != 1 || len(w.v0.Messages()) != 1 {
			t.Errorf("%s: channel-wide post fanned out v2=%d v1=%d v0=%d, want 1 each",
				n, len(w.v2.Messages()), len(w.v1.Messages()), len(w.v0.Messages()))
		}
	}
	if seen := f.rec.seen(); len(seen) != 1 {
		t.Errorf("Broadcaster tap saw %v, want just the channel-wide post", seen)
	}
}

func sortedIDs(ids ...int64) []int64 {
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// A v0 or v1 post stays channel-wide and reaches v2 sockets; an old client
// cannot create a scoped message.
func TestV0AndV1PostsAreChannelWide(t *testing.T) {
	f := newScopedFixture(t)
	w := newHubWatch(f, f.p("olga").ID)
	for _, path := range []string{"/v0/channels/ops/messages", "/v1/channels/ops/messages"} {
		res := f.callREST(t, "POST", path, f.p("ann").token, `{"body":"hello"}`)
		if res.status != http.StatusCreated {
			t.Fatalf("%s = %d %s", path, res.status, res.body)
		}
		// An audience on a v0/v1 post is an unknown field and refused.
		res = f.callREST(t, "POST", path, f.p("ann").token, `{"body":"hello",`+netAudience(f.net1.ID)+`}`)
		if res.status != http.StatusBadRequest {
			t.Errorf("%s with an audience = %d %s, want 400", path, res.status, res.body)
		}
	}
	if len(w.v2.Messages()) != 2 {
		t.Errorf("v2 subscriber heard %d of the 2 channel-wide posts", len(w.v2.Messages()))
	}
	ids, _ := listIDs(t, f.callREST(t, "GET", "/v2/channels/ops/messages", f.p("olga").token, "").body)
	if len(ids) != 2 {
		t.Errorf("v2 list = %v, want both channel-wide posts", ids)
	}
}

// Agents need the matching manifest grant in the channel to post a scoped
// message. Each grant allows exactly its own case and each refusal is audited
// once.
func TestScopedPostAgentGrants(t *testing.T) {
	f := newScopedFixture(t)
	type agentSpec struct {
		caps  []schema.Capability
		perms []schema.ChannelPermission
	}
	agents := map[string]agentSpec{
		"gnet":       {nil, []schema.ChannelPermission{schema.ChannelPermissionPostNet}},
		"gwhisper":   {nil, []schema.ChannelPermission{schema.ChannelPermissionWhisper}},
		"gboth":      {nil, []schema.ChannelPermission{schema.ChannelPermissionWhisper, schema.ChannelPermissionWhisperAgent}},
		"gagentonly": {nil, []schema.ChannelPermission{schema.ChannelPermissionWhisperAgent}},
		"gpost":      {nil, []schema.ChannelPermission{schema.ChannelPermissionPost}},
		"gnone":      {nil, []schema.ChannelPermission{schema.ChannelPermissionRead}},
		"gnocap":     {[]schema.Capability{schema.CapabilityMessagesRead}, []schema.ChannelPermission{schema.ChannelPermissionPostNet, schema.ChannelPermissionWhisper, schema.ChannelPermissionWhisperAgent}},
	}
	for name, spec := range agents {
		f.add(t, name, store.PrincipalAgent, true)
		f.manifest(t, name, spec.caps, spec.perms...)
		// Every agent is on net1 as a member so the net itself never refuses.
		f.seat(t, "net1", name, schema.NetRoleMember)
	}
	netBody := `{"body":"x",` + netAudience(f.net1.ID) + `}`
	humanWhisper := `{"body":"x",` + whisperAudience(f.p("wes").ID) + `}`
	agentWhisper := `{"body":"x",` + whisperAudience(f.p("aria").ID) + `}`
	mixedWhisper := `{"body":"x",` + whisperAudience(f.p("wes").ID, f.p("aria").ID) + `}`
	wide := `{"body":"x"}`

	tests := []struct {
		name  string
		who   string
		body  string
		allow bool
	}{
		{"post_net allows a net post", "gnet", netBody, true},
		{"whisper does not allow a net post", "gwhisper", netBody, false},
		{"channel-wide post does not allow a net post", "gpost", netBody, false},
		{"no scoped grant does not allow a net post", "gnone", netBody, false},
		{"post_net alone does not allow a channel-wide post", "gnet", wide, false},
		{"the capability is needed too", "gnocap", netBody, false},

		{"whisper allows a whisper to humans", "gwhisper", humanWhisper, true},
		{"post_net does not allow a whisper", "gnet", humanWhisper, false},
		{"channel-wide post does not allow a whisper", "gpost", humanWhisper, false},
		{"whisper alone does not allow a whisper to an agent", "gwhisper", agentWhisper, false},
		{"whisper alone does not allow a mixed whisper", "gwhisper", mixedWhisper, false},
		{"whisper_agent alone does not allow a whisper", "gagentonly", agentWhisper, false},
		{"whisper and whisper_agent allow a whisper to an agent", "gboth", agentWhisper, true},
		{"whisper and whisper_agent allow a mixed whisper", "gboth", mixedWhisper, true},
		{"whisper_agent is not needed for humans", "gboth", humanWhisper, true},

		{"post allows a channel-wide v2 post", "gpost", wide, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			denials := func() int { return countAction(f.audit(t), "access_denied") }
			beforeDenials, beforeMsgs := denials(), f.messageCount(t)
			got := f.postV2(t, tt.who, tt.body)
			wantStatus, wantDenials, wantMsgs := http.StatusCreated, 0, 1
			if !tt.allow {
				wantStatus, wantDenials, wantMsgs = http.StatusForbidden, 1, 0
			}
			if got.status != wantStatus {
				t.Fatalf("status = %d, want %d; body %s", got.status, wantStatus, got.body)
			}
			if n := denials() - beforeDenials; n != wantDenials {
				t.Errorf("access_denied events = %d, want %d", n, wantDenials)
			}
			if n := f.messageCount(t) - beforeMsgs; n != wantMsgs {
				t.Errorf("messages stored = %d, want %d", n, wantMsgs)
			}
		})
	}
	// A refusal is a manifest denial like any other: actor, subject, target.
	var last store.AuditEvent
	for _, e := range f.audit(t) {
		if e.Action == "access_denied" {
			last = e
		}
	}
	if !strings.HasPrefix(last.Actor, "principal:") || last.Subject != "POST /v2/channels/{channel}/messages" || !strings.Contains(last.Detail, fmt.Sprintf("target=channel:%d", f.ops.ID)) {
		t.Errorf("denial audit = %+v", last)
	}
}

// Each scoped post writes one message_scoped event in the insert transaction
// naming the recipients; a channel-wide post writes none; no body appears in
// the audit log.
func TestScopedPostAudit(t *testing.T) {
	f := newScopedFixture(t)
	wide := f.mustPost(t, "olga", `{"body":"SECRET-wide"}`)
	net := f.mustPost(t, "ann", `{"body":"SECRET-net",`+netAudience(f.net1.ID)+`}`)
	whisper := f.mustPost(t, "olga", `{"body":"SECRET-whisper",`+whisperAudience(f.p("wes").ID)+`}`)

	scoped := map[string]store.AuditEvent{}
	for _, e := range f.audit(t) {
		if strings.Contains(e.Actor+e.Subject+e.Detail, "SECRET") {
			t.Errorf("audit event carries a message body: %+v", e)
		}
		if e.Action == store.AuditMessageScoped {
			scoped[e.Subject] = e
		}
	}
	if len(scoped) != 2 {
		t.Fatalf("message_scoped events = %d, want 2", len(scoped))
	}
	if _, ok := scoped[fmt.Sprintf("message:%d", wide)]; ok {
		t.Error("a channel-wide post wrote message_scoped")
	}
	ids := func(names ...string) string {
		var all []int64
		for _, n := range names {
			all = append(all, f.p(n).ID)
		}
		parts := []string{}
		for _, id := range sortedIDs(all...) {
			parts = append(parts, fmt.Sprint(id))
		}
		return strings.Join(parts, ",")
	}
	wantNet := fmt.Sprintf("channel=%d audience=net net=%d recipients=%s", f.ops.ID, f.net1.ID, ids("ann", "nina", "mona", "aria", "dina"))
	wantWhisper := fmt.Sprintf("channel=%d audience=principals recipients=%s", f.ops.ID, ids("olga", "wes"))
	if e := scoped[fmt.Sprintf("message:%d", net)]; e.Detail != wantNet || e.Actor != fmt.Sprintf("principal:%d", f.p("ann").ID) {
		t.Errorf("net audit = %+v, want detail %q", e, wantNet)
	}
	if e := scoped[fmt.Sprintf("message:%d", whisper)]; e.Detail != wantWhisper || e.Actor != fmt.Sprintf("principal:%d", f.p("olga").ID) {
		t.Errorf("whisper audit = %+v, want detail %q", e, wantWhisper)
	}
}

// Joining a net later reveals no history, leaving it hides nothing received,
// and being removed from the channel hides everything, through the real
// endpoints.
func TestScopedSnapshotThroughTheAPI(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	read := func(who string) []int64 {
		t.Helper()
		res := f.callREST(t, "GET", "/v2/channels/ops/messages", f.p(who).token, "")
		if res.status != http.StatusOK {
			t.Fatalf("%s list = %d %s", who, res.status, res.body)
		}
		ids, _ := listIDs(t, res.body)
		return ids
	}
	before := f.mustPost(t, "ann", `{"body":"before",`+netAudience(f.net1.ID)+`}`)
	f.seat(t, "net1", "olga", schema.NetRoleMonitor)
	after := f.mustPost(t, "ann", `{"body":"after",`+netAudience(f.net1.ID)+`}`)
	if got, want := read("olga"), []int64{after}; !reflect.DeepEqual(got, want) {
		t.Errorf("late joiner reads %v, want %v", got, want)
	}

	if _, err := f.srv.store.RemoveNetMember(ctx, "system", f.ops.ID, "net1", f.p("nina").ID); err != nil {
		t.Fatal(err)
	}
	later := f.mustPost(t, "ann", `{"body":"later",`+netAudience(f.net1.ID)+`}`)
	if got, want := read("nina"), []int64{before, after}; !reflect.DeepEqual(got, want) {
		t.Errorf("leaver reads %v, want %v (and not %d)", got, want, later)
	}

	// Removal from the channel: sockets close and nothing is readable.
	sock := openSocket(t, f.base, "/v2/ws?channel=ops", f.p("mona").token)
	if sock.status != http.StatusSwitchingProtocols {
		t.Fatalf("mona's socket = %d", sock.status)
	}
	if got := read("mona"); !reflect.DeepEqual(got, []int64{before, after, later}) {
		t.Fatalf("mona reads %v before removal", got)
	}
	if rec := f.do(t, "DELETE", fmt.Sprintf("/v1/channels/ops/members/%d", f.p("mona").ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	}
	res := f.callREST(t, "GET", "/v2/channels/ops/messages", f.p("mona").token, "")
	if res.status != http.StatusNotFound {
		t.Errorf("removed member list = %d %s, want 404", res.status, res.body)
	}
	ctx2, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The server must close the socket, with the membership reason. A read
	// that merely times out would also be an error, so the close status is
	// what is asserted.
	_, _, err := sock.conn.Read(ctx2)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("removed member's socket: read error = %v, want a policy-violation close", err)
	}
	// A message posted after the removal is not delivered to anyone removed.
	f.mustPost(t, "ann", `{"body":"post-removal",`+netAudience(f.net1.ID)+`}`)
}

// next_after pages through interleaved scoped and channel-wide messages on all
// three list versions: a reader steps over messages it cannot see without
// skipping visible ones or looping.
func TestScopedListPaging(t *testing.T) {
	f := newScopedFixture(t)
	ids := f.postScopedCorpus(t)
	// More traffic, so the pages are not all one message.
	for i := 0; i < 4; i++ {
		f.mustPost(t, "olga", fmt.Sprintf(`{"body":"extra wide %d"}`, i))
		f.mustPost(t, "ann", `{"body":"extra net",`+netAudience(f.net1.ID)+`}`)
		f.mustPost(t, "ann", `{"body":"extra whisper",`+whisperAudience(f.p("wes").ID)+`}`)
	}
	for _, version := range []string{"v0", "v1", "v2"} {
		for _, who := range []string{"nina", "wes", "olga", "root"} {
			for _, limit := range []int{1, 2, 3, 7, 100} {
				t.Run(fmt.Sprintf("%s/%s/limit %d", version, who, limit), func(t *testing.T) {
					tok := f.p(who).token
					fullPath := "/" + version + "/channels/ops/messages?limit=100"
					want, next := listIDs(t, f.callREST(t, "GET", fullPath, tok, "").body)
					if next != 0 {
						t.Fatalf("a 100-limit page still has next_after %d", next)
					}
					var got []int64
					after := int64(0)
					for pages := 0; ; pages++ {
						if pages > 200 {
							t.Fatal("paging did not terminate")
						}
						path := fmt.Sprintf("/%s/channels/ops/messages?limit=%d&after=%d", version, limit, after)
						res := f.callREST(t, "GET", path, tok, "")
						if res.status != http.StatusOK {
							t.Fatalf("%s = %d %s", path, res.status, res.body)
						}
						page, nextAfter := listIDs(t, res.body)
						got = append(got, page...)
						if nextAfter == 0 {
							break
						}
						if len(page) == 0 || nextAfter != page[len(page)-1] {
							t.Fatalf("next_after %d does not follow page %v", nextAfter, page)
						}
						after = nextAfter
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("paged %v, want %v", got, want)
					}
					if version != "v2" {
						for _, id := range got {
							for _, l := range []string{msgNet1, msgNet2, msgWhisper1, msgWhisper2} {
								if ids[l] == id {
									t.Errorf("%s page contains scoped message %s", version, l)
								}
							}
						}
					}
				})
			}
		}
	}
}

// With authentication off there is no verified author or reader: a scoped post
// is refused, and every read returns channel-wide messages only.
func TestScopedMessagesAuthOff(t *testing.T) {
	ctx := context.Background()
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthOff})
	base := wsTestServer(t, srv)
	ch, err := srv.store.CreateChannel(ctx, "ops")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) store.Principal {
		p, err := srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.store.AddChannelMember(ctx, "system", ch.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := mk("a"), mk("b")
	n, err := srv.store.CreateNet(ctx, "system", ch.ID, "n", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []store.Principal{a, b} {
		if _, err := srv.store.PutNetMember(ctx, "system", ch.ID, "n", p.ID, schema.NetRoleMember, 0); err != nil {
			t.Fatal(err)
		}
	}
	do := func(method, path, body string) wireResult {
		t.Helper()
		f := &authFixture{srv: srv}
		return f.callREST(t, method, path, "", body)
	}

	tests := []struct {
		name string
		body string
	}{
		{"net post", fmt.Sprintf(`{"author_id":%d,"body":"x","audience":{"kind":"net","net_id":%d}}`, a.ID, n.ID)},
		{"whisper", fmt.Sprintf(`{"author_id":%d,"body":"x","audience":{"kind":"principals","principal_ids":[%d]}}`, a.ID, b.ID)},
		{"whisper without an author", fmt.Sprintf(`{"body":"x","audience":{"kind":"principals","principal_ids":[%d]}}`, b.ID)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := do("POST", "/v2/channels/ops/messages", tt.body)
			if res.status != http.StatusBadRequest {
				t.Fatalf("status = %d %s, want 400", res.status, res.body)
			}
			var e schema.Error
			if err := json.Unmarshal([]byte(res.body), &e); err != nil || e.Code != "audience_requires_auth" {
				t.Errorf("body = %s, want audience_requires_auth", res.body)
			}
			if got, _ := srv.store.CountMessages(ctx, ch.ID); got != 0 {
				t.Errorf("a refused post stored %d messages", got)
			}
		})
	}

	// A channel-wide v2 post still works.
	if res := do("POST", "/v2/channels/ops/messages", fmt.Sprintf(`{"author_id":%d,"body":"open"}`, a.ID)); res.status != http.StatusCreated {
		t.Fatalf("channel-wide v2 post = %d %s", res.status, res.body)
	}
	sock := openSocket(t, base, "/v2/ws?channel=ops", "")
	if sock.status != http.StatusSwitchingProtocols {
		t.Fatalf("v2 socket = %d", sock.status)
	}
	// A scoped message that exists (made by an identified path, as MCP will
	// in #117) is neither listed nor delivered to anyone unidentified.
	m, rec, err := srv.store.InsertScopedMessage(ctx, store.ScopedPost{
		ChannelID: ch.ID, AuthorID: a.ID, Body: "SECRET", Audience: schema.Audience{Kind: schema.AudienceKindNet, NetID: n.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.hub.BroadcastMessageV2(ctx, messageV2FromStore(m), rec)
	sentinel := func() int64 {
		res := do("POST", "/v1/channels/ops/messages", fmt.Sprintf(`{"author_id":%d,"body":"after"}`, a.ID))
		var resp schema.PostMessageResponseV1
		if err := json.Unmarshal([]byte(res.body), &resp); err != nil || res.status != http.StatusCreated {
			t.Fatalf("sentinel = %d %s", res.status, res.body)
		}
		return resp.Message.ID
	}()
	for _, raw := range sock.readUntil(t, sentinel) {
		if bytes.Contains(raw, []byte("SECRET")) {
			t.Errorf("an unidentified socket received a scoped message: %s", raw)
		}
	}
	for _, version := range []string{"v0", "v1", "v2"} {
		res := do("GET", "/"+version+"/channels/ops/messages", "")
		if res.status != http.StatusOK || strings.Contains(res.body, "SECRET") {
			t.Errorf("%s list = %d %s", version, res.status, res.body)
		}
		if ids, _ := listIDs(t, res.body); len(ids) != 2 {
			t.Errorf("%s list = %v, want the 2 channel-wide messages", version, ids)
		}
	}
}

// The visibility reader comes from the authenticated caller in the request
// context and from nothing the client sends. The structural guard accepts any
// reader built by readerFor, so readerFor itself is pinned here: no query
// parameter, header or body field can name the reader, and only v2 is Scoped.
func TestReaderForUsesOnlyTheAuthenticatedCaller(t *testing.T) {
	spoof := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/v2/channels/ops/messages?as=7&principal_id=7&reader=7&author_id=7", strings.NewReader(`{"principal_id":7}`))
		for _, h := range []string{"X-Principal-Id", "X-Conch-Principal", "X-Forwarded-User", "X-User-Id"} {
			r.Header.Set(h, "7")
		}
		return r
	}
	for _, v := range []apiVersion{apiV0, apiV1, apiV2} {
		got := readerFor(spoof(), v)
		if got.PrincipalID != 0 {
			t.Errorf("version %d, no caller: reader principal = %d, want 0", v, got.PrincipalID)
		}
		if got.Scoped != (v == apiV2) {
			t.Errorf("version %d: Scoped = %v, want %v", v, got.Scoped, v == apiV2)
		}
	}
	caller := store.Principal{ID: 3, Kind: store.PrincipalHuman, Name: "ann"}
	authed := spoof()
	authed = authed.WithContext(withCaller(authed.Context(), caller))
	if got := readerFor(authed, apiV2); got.PrincipalID != 3 || !got.Scoped {
		t.Errorf("with caller 3 on v2: reader = %+v, want principal 3, scoped", got)
	}
	if got := readerFor(authed, apiV1); got.PrincipalID != 3 || got.Scoped {
		t.Errorf("with caller 3 on v1: reader = %+v, want principal 3, not scoped", got)
	}
}

// An agent that may whisper to humans but not to agents must not be able to
// use the difference in refusals to learn about principals outside the
// channel. A target who is not a member gets the one invalid_audience answer
// whether it is an agent, a human, or no principal at all, and writes no
// denial; only a target who IS a member and an agent gets the grant refusal.
func TestAgentWhisperDoesNotRevealOutsiders(t *testing.T) {
	f := newScopedFixture(t)
	f.add(t, "gwhisper", store.PrincipalAgent, true)
	f.manifest(t, "gwhisper", nil, schema.ChannelPermissionWhisper)
	f.add(t, "outside-agent", store.PrincipalAgent, false)
	f.add(t, "outside-human", store.PrincipalHuman, false)

	type answer struct {
		status int
		body   string
	}
	ask := func(target int64) (answer, int) {
		t.Helper()
		before := countAction(f.audit(t), "access_denied")
		res := f.postV2(t, "gwhisper", `{"body":"x",`+whisperAudience(target)+`}`)
		return answer{res.status, res.body}, countAction(f.audit(t), "access_denied") - before
	}
	outsideAgent, d1 := ask(f.p("outside-agent").ID)
	outsideHuman, d2 := ask(f.p("outside-human").ID)
	nobody, d3 := ask(99999)
	if outsideAgent.status != http.StatusBadRequest || !strings.Contains(outsideAgent.body, "invalid_audience") {
		t.Fatalf("whisper to an agent outside the channel = %d %s, want 400 invalid_audience", outsideAgent.status, outsideAgent.body)
	}
	if outsideAgent != outsideHuman || outsideAgent != nobody {
		t.Errorf("answers differ by what the outsider is:\n agent  %+v\n human  %+v\n nobody %+v", outsideAgent, outsideHuman, nobody)
	}
	if d1+d2+d3 != 0 {
		t.Errorf("refusing an outsider wrote %d access_denied events, want none", d1+d2+d3)
	}
	// The grant still bites where it should: a member who is an agent.
	if inside, denials := ask(f.p("aria").ID); inside.status != http.StatusForbidden || denials != 1 {
		t.Errorf("whisper to a member agent = %d with %d denials, want 403 and one", inside.status, denials)
	}
	if n := f.messageCount(t); n != 0 {
		t.Errorf("%d messages were stored by refused whispers", n)
	}
}

// Issue #149. An agent's scoped post refused by the net's roster leaves an
// access_denied row, over REST as over MCP (both end in storeScopedPost): it
// only monitors the net, or it is not on it. A human's refusal leaves none,
// like every other human refusal. Not-on, archived and unknown nets give the
// same row, with no net id in it, as they give the same answer.
func TestNetLevelRefusalsAreAuditedForAgents(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	grants := []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPostNet}
	f.add(t, "watcher", store.PrincipalAgent, true) // monitors net1
	f.manifest(t, "watcher", nil, grants...)
	f.seat(t, "net1", "watcher", schema.NetRoleMonitor)
	f.add(t, "stranger", store.PrincipalAgent, true) // on no net
	f.manifest(t, "stranger", nil, grants...)
	gone := f.net(t, "gone")
	f.seat(t, "gone", "stranger", schema.NetRoleMember)
	if _, err := f.srv.store.ArchiveNet(ctx, "system", f.ops.ID, "gone"); err != nil {
		t.Fatal(err)
	}
	// A live net of another channel, with the agent seated on it there: from
	// ops it is one more net the agent is "not on".
	other, err := f.srv.store.CreateChannel(ctx, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.AddChannelMember(ctx, "system", other.ID, f.p("stranger").ID, 0); err != nil {
		t.Fatal(err)
	}
	foreign, err := f.srv.store.CreateNet(ctx, "system", other.ID, "foreign", f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.PutNetMember(ctx, "system", other.ID, "foreign", f.p("stranger").ID, schema.NetRoleMember, 0); err != nil {
		t.Fatal(err)
	}
	denials := func() []store.AuditEvent {
		var out []store.AuditEvent
		for _, e := range f.audit(t) {
			if e.Action == "access_denied" {
				out = append(out, e)
			}
		}
		return out
	}
	const route = "POST /v2/channels/{channel}/messages"
	tests := []struct {
		name       string
		who        string
		netID      int64
		wantStatus int
		wantCode   string
		wantReason string // "" for no audit row
	}{
		{"agent monitor", "watcher", f.net1.ID, http.StatusForbidden, "forbidden", denyNetMonitorOnly},
		{"agent not on the net", "stranger", f.net1.ID, http.StatusNotFound, "net_not_found", denyNetNotOn},
		{"agent, archived net it was on", "stranger", gone.ID, http.StatusNotFound, "net_not_found", denyNetNotOn},
		{"agent, unknown net", "stranger", 424242, http.StatusNotFound, "net_not_found", denyNetNotOn},
		{"agent, a net of another channel it is on there", "stranger", foreign.ID, http.StatusNotFound, "net_not_found", denyNetNotOn},
		{"human monitor", "mona", f.net1.ID, http.StatusForbidden, "forbidden", ""},
		{"human not on the net", "olga", f.net1.ID, http.StatusNotFound, "net_not_found", ""},
		{"human, unknown net", "olga", 424242, http.StatusNotFound, "net_not_found", ""},
	}
	var notOn []store.AuditEvent
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, msgs := len(denials()), f.messageCount(t)
			got := f.postV2(t, tt.who, `{"body":"x",`+netAudience(tt.netID)+`}`)
			if got.status != tt.wantStatus || !strings.Contains(got.body, `"`+tt.wantCode+`"`) {
				t.Fatalf("answer = %d %s, want %d %s", got.status, got.body, tt.wantStatus, tt.wantCode)
			}
			if n := f.messageCount(t) - msgs; n != 0 {
				t.Errorf("a refused post stored %d messages", n)
			}
			rows := denials()[before:]
			if tt.wantReason == "" {
				if len(rows) != 0 {
					t.Errorf("a human's refusal wrote %d access_denied rows: %+v", len(rows), rows)
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("access_denied rows = %d, want 1: %+v", len(rows), rows)
			}
			e := rows[0]
			wantDetail := fmt.Sprintf("capability=%s target=channel:%d reason=%s", schema.CapabilityMessagesPost, f.ops.ID, tt.wantReason)
			if e.Actor != fmt.Sprintf("principal:%d", f.p(tt.who).ID) || e.Subject != route || e.Detail != wantDetail {
				t.Errorf("audit row = %+v, want actor principal:%d subject %q detail %q", e, f.p(tt.who).ID, route, wantDetail)
			}
			if tt.wantReason == denyNetNotOn {
				notOn = append(notOn, e)
			}
		})
	}
	if len(notOn) != 4 {
		t.Fatalf("net_not_on rows = %d, want 4", len(notOn))
	}
	for _, e := range notOn[1:] {
		if e.Actor != notOn[0].Actor || e.Subject != notOn[0].Subject || e.Detail != notOn[0].Detail {
			t.Errorf("not-on, archived, unknown and other-channel nets left different audit rows:\n %+v\n %+v", notOn[0], e)
		}
	}
}

// A scoped post by an agent that is refused before the net is looked at still
// leaves exactly one access_denied row: the roster reasons of issue #149 are
// never added on top of a membership or manifest refusal.
func TestNetPostRefusedEarlierWritesOneRow(t *testing.T) {
	f := newScopedFixture(t)
	f.add(t, "nogrant", store.PrincipalAgent, true) // in the channel, no post_net
	f.manifest(t, "nogrant", nil, schema.ChannelPermissionRead)
	f.seat(t, "net1", "nogrant", schema.NetRoleMonitor)
	count := func(reason string) (total, withReason int) {
		for _, e := range f.audit(t) {
			if e.Action == "access_denied" {
				total++
				if strings.HasSuffix(e.Detail, "reason="+reason) {
					withReason++
				}
			}
		}
		return total, withReason
	}
	tests := []struct {
		who, reason string
		status      int
	}{
		{"nogrant", denyAudienceGrant, http.StatusForbidden}, // also a monitor: the manifest answers first
		{"nomad", denyNotMember, http.StatusNotFound},        // not in the channel at all
	}
	for _, tt := range tests {
		before, _ := count(tt.reason)
		got := f.postV2(t, tt.who, `{"body":"x",`+netAudience(f.net1.ID)+`}`)
		if got.status != tt.status {
			t.Fatalf("%s: status = %d %s, want %d", tt.who, got.status, got.body, tt.status)
		}
		after, withReason := count(tt.reason)
		if after-before != 1 || withReason < 1 {
			t.Errorf("%s: %d access_denied rows written, want exactly one, with reason %s", tt.who, after-before, tt.reason)
		}
	}
}
