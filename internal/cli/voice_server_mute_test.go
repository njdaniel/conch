package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/njdaniel/conch/pkg/schema"
)

// The moderator's voice mute in the CLI (issue #3608): server-mute,
// server-unmute and server-mutes against a fake of the three routes, and what
// voice status shows of it.

func muteEntry(id, by int64, name string) schema.ChannelVoiceMuteV1 {
	return schema.ChannelVoiceMuteV1{PrincipalID: id, Name: name, CreatedBy: by,
		CreatedAt: schema.NewTimestamp(time.Date(2026, time.December, 30, 8, 0, 0, 0, time.UTC))}
}

func TestVoiceServerMuteCommands(t *testing.T) {
	const at = "2026-12-30T08:00:00Z"
	const muted = "principal 7 is muted for everyone in the voice of general (they may already have been); they can still listen, and a camera or screen share, with its sound, goes on\n"
	const unmuted = "principal 7 has no moderator's mute in the voice of general (any there was is lifted); their own mute is not changed\n"
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	list := func(pages map[string]schema.ListChannelVoiceMutesResponseV1) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(pages[r.URL.Query().Get("after")])
		}
	}
	two := list(map[string]schema.ListChannelVoiceMutesResponseV1{
		"":  {Mutes: []schema.ChannelVoiceMuteV1{muteEntry(3, 9, "ann")}, NextAfter: 3},
		"3": {Mutes: []schema.ChannelVoiceMuteV1{muteEntry(7, 0, "bo b\x1b[2J\nfake")}},
	})
	none := list(map[string]schema.ListChannelVoiceMutesResponseV1{"": {Mutes: []schema.ChannelVoiceMuteV1{}}})
	refuse := func(status int, code string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(schema.Error{Code: code, Message: "SERVERWORDS about the target"})
		}
	}
	const path = "/v1/channels/general/voice/participants/7/mute"
	const mutesPath = "/v1/channels/general/voice/mutes"

	type test struct {
		name     string
		args     []string
		handler  http.HandlerFunc
		requests []string
		wantOut  string
		wantErr  string // the whole error line, or a part of a usage error
	}
	tests := []test{
		{"mute", []string{"server-mute", "general", "7"}, ok, []string{"PUT " + path}, muted, ""},
		{"unmute", []string{"server-unmute", "general", "7"}, ok, []string{"DELETE " + path}, unmuted, ""},
		{"list, every page, names safe", []string{"server-mutes", "general"}, two, []string{"GET " + mutesPath, "GET " + mutesPath + "?after=3"},
			"3 ann muted-by 9 at " + at + "\n7 \"bo b\\x1b[2J\\nfake\" muted-by unknown at " + at + "\n", ""},
		{"list, empty", []string{"server-mutes", "general"}, none, []string{"GET " + mutesPath}, "nobody is muted by a moderator in the voice of general\n", ""},
		{"list, json, empty", []string{"server-mutes", "general", "--json"}, none, []string{"GET " + mutesPath}, "{\"mutes\":[]}\n", ""},
		{"list, invalid document", []string{"server-mutes", "general"}, list(nil), []string{"GET " + mutesPath}, "", "cli: invalid voice mute list"},

		{"mute, no person", []string{"server-mute", "general"}, ok, nil, "", "cli: voice server-mute: expected <channel> <principal-id>"},
		{"unmute, a name", []string{"server-unmute", "general", "bob"}, ok, nil, "", "cli: voice server-unmute: principal-id must be a positive integer"},
		{"list, no channel", []string{"server-mutes"}, ok, nil, "", "cli: voice server-mutes: expected <channel>"},
	}
	refusals := []struct {
		name, mute, unmute string
		handler            http.HandlerFunc
	}{
		{"forbidden", serverMuteRefusals["forbidden"], serverUnmuteRefusals["forbidden"], refuse(http.StatusForbidden, "forbidden")},
		{"a permission", "you do not have the manage_channels permission, which this needs", "", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(schema.Error{Code: schema.ErrorCodePermissionDenied, Permission: schema.PermManageChannels, Message: "SERVERWORDS"})
		}},
		{"no channel", "no such channel, or you cannot see it", "", refuse(http.StatusNotFound, "channel_not_found")},
		{"no person", "no such person", "", refuse(http.StatusNotFound, "principal_not_found")},
		{"a server without the routes", voiceMuteRouteMissing, "", http.NotFound},
	}
	for _, r := range refusals {
		unmute := r.unmute
		if unmute == "" {
			unmute = r.mute
		}
		tests = append(tests,
			test{"mute refused: " + r.name, []string{"server-mute", "general", "7"}, r.handler, []string{"PUT " + path}, "", r.mute},
			test{"unmute refused: " + r.name, []string{"server-unmute", "general", "7"}, r.handler, []string{"DELETE " + path}, "", unmute},
			test{"list refused: " + r.name, []string{"server-mutes", "general"}, r.handler, []string{"GET " + mutesPath}, "", r.mute},
		)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", "tok")
			var mu sync.Mutex
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.Method+" "+r.URL.RequestURI())
				mu.Unlock()
				tt.handler(w, r)
			}))
			defer srv.Close()
			args := append(append([]string{"voice"}, tt.args...), "--server", srv.URL)
			stdout, stderr, err := runCLI(t, "", args...)
			switch {
			case tt.wantErr == "":
				if err != nil {
					t.Fatalf("err = %v, want exit 0", err)
				}
			case err == nil || !strings.HasPrefix(err.Error(), tt.wantErr):
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			case strings.ContainsAny(err.Error(), "\n\x1b") || strings.Contains(err.Error(), "SERVERWORDS"):
				t.Errorf("error line = %q", err.Error())
			}
			if stdout != tt.wantOut || stderr != "" {
				t.Errorf("stdout = %q, stderr = %q; want %q and none", stdout, stderr, tt.wantOut)
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.Join(seen, "|") != strings.Join(tt.requests, "|") {
				t.Errorf("requests = %v, want %v", seen, tt.requests)
			}
		})
	}
}

// --json is one list document with every page's mutes in it.
func TestVoiceServerMutesJSON(t *testing.T) {
	isolateConfig(t)
	t.Setenv("CONCH_TOKEN", "tok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := schema.ListChannelVoiceMutesResponseV1{Mutes: []schema.ChannelVoiceMuteV1{muteEntry(3, 9, "ann")}, NextAfter: 3}
		if r.URL.Query().Get("after") == "3" {
			page = schema.ListChannelVoiceMutesResponseV1{Mutes: []schema.ChannelVoiceMuteV1{muteEntry(7, 0, "bob")}}
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	stdout, _, err := runCLI(t, "", "voice", "server-mutes", "--json", "general", "--server", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var got schema.ListChannelVoiceMutesResponseV1
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if err := got.Validate(); err != nil || len(got.Mutes) != 2 || got.Mutes[1].Name != "bob" || got.NextAfter != 0 {
		t.Errorf("document = %+v (%v), stdout %q", got, err, stdout)
	}
}

func TestVoiceStatusModeratorMute(t *testing.T) {
	const at = "2026-10-09T08:30:00Z"
	joined := voicePerson(3, false).JoinedAt
	person := func(id int64, own, server bool) schema.VoiceParticipantV3 {
		return schema.VoiceParticipantV3{PrincipalID: id, CanPublish: true, JoinedAt: joined, Muted: own, ServerMuted: server}
	}
	// talking is what a server that lags behind a mute could send: the
	// mute wins.
	talking := person(8, false, true)
	talking.Transmitting = true
	camera := person(9, true, true)
	camera.Camera = true
	v3 := schema.VoicePresenceV3{Schema: schema.VoicePresenceSchemaV3, ChannelID: 1, Configured: true, Available: true,
		Rooms: []schema.VoicePresenceRoomV3{{Participants: []schema.VoiceParticipantV3{
			person(3, false, false), person(4, true, false), person(5, false, true), talking, camera,
		}}}}
	marked := "3 - quiet " + at + "\n4 - quiet+muted " + at + "\n5 - quiet+server-muted " + at + "\n" +
		"8 - quiet+server-muted " + at + "\n9 - quiet+camera+muted+server-muted " + at + "\n"
	v2 := voiceDoc(true, true, voicePerson(3, false))

	tests := []struct {
		name       string
		refusal    string // the code a v3 request is refused with, "" to serve it
		wantOut    string
		wantErr    string
		wantAsking []string
	}{
		{name: "marks", wantOut: marked, wantAsking: []string{schema.VoicePresenceSchemaV3}},
		{name: "an older server is asked for v2", refusal: "invalid_request", wantOut: "3 - quiet " + at + "\n",
			wantAsking: []string{schema.VoicePresenceSchemaV3, schema.VoicePresenceSchemaV2}},
		{name: "another refusal is not retried", refusal: "channel_not_found", wantErr: "nope",
			wantAsking: []string{schema.VoicePresenceSchemaV3}},
	}
	voiceNow = func() time.Time { return time.Date(2026, time.October, 9, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { voiceNow = time.Now })
	for _, tt := range tests {
		for _, watch := range []bool{false, true} {
			mode := "once"
			if watch {
				mode = "watch"
			}
			t.Run(tt.name+"/"+mode, func(t *testing.T) {
				isolateConfig(t)
				t.Setenv("CONCH_TOKEN", "tok")
				var mu sync.Mutex
				var asked []string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/channels/general/voice" && r.URL.Path != "/v1/voice/ws" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					version := r.URL.Query().Get(schema.VoicePresenceSchemaParam)
					mu.Lock()
					asked = append(asked, version)
					mu.Unlock()
					if version == schema.VoicePresenceSchemaV3 && tt.refusal != "" {
						w.WriteHeader(http.StatusBadRequest)
						_ = json.NewEncoder(w).Encode(schema.Error{Code: tt.refusal, Message: "nope"})
						return
					}
					var doc any = v3
					if version == schema.VoicePresenceSchemaV2 {
						doc = v2
					}
					if r.URL.Path != "/v1/voice/ws" {
						_ = json.NewEncoder(w).Encode(doc)
						return
					}
					conn, err := websocket.Accept(w, r, nil)
					if err != nil {
						return
					}
					defer func() { _ = conn.CloseNow() }()
					_ = wsjson.Write(context.WithoutCancel(r.Context()), conn, doc)
					_ = conn.Close(websocket.StatusNormalClosure, "")
				}))
				defer srv.Close()
				args := []string{"voice", "status", "general", "--server", srv.URL}
				want := tt.wantOut
				if watch {
					args = append(args, "--watch")
					if want != "" {
						want = "--- 2026-10-09T09:00:00Z\n" + want
					}
				}
				stdout, _, err := runCLI(t, "", args...)
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				if stdout != want {
					t.Errorf("stdout =\n%s\nwant\n%s", stdout, want)
				}
				mu.Lock()
				defer mu.Unlock()
				if strings.Join(asked, "|") != strings.Join(tt.wantAsking, "|") {
					t.Errorf("asked for %v, want %v", asked, tt.wantAsking)
				}
			})
		}
	}
}

// The help says that the two mutes are not the same, from both sides.
func TestUsageTellsTheTwoVoiceMutesApart(t *testing.T) {
	var buf bytes.Buffer
	Usage(&buf)
	help := strings.Join(strings.Fields(buf.String()), " ")
	for _, want := range []string{
		"conch voice server-mute [--server <url>] <channel> <principal-id>",
		"conch voice server-unmute [--server <url>] <channel> <principal-id>",
		"conch voice server-mutes [--server <url>] [--json] <channel>",
		"it is not a moderator's mute, which is 'voice server-mute'",
		"Unlike 'voice mute', which only changes what you hear, it holds for everyone",
		"+server-muted",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}
