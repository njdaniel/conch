package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

const voiceTestManifest = `{"display_name":"scout","tier":"A","capabilities":["messages.read","voice.join"],"channels":[{"channel_id":9,"permissions":["read","voice_listen","voice_talk"]}]}`

// TestManifestPutAsksBeforeGivingVoice: a manifest write that adds a voice
// grant says what it means and asks first (issue #3241). Without a yes, or on
// a pipe without --yes, no write is sent. One that adds none says nothing.
func TestManifestPutAsksBeforeGivingVoice(t *testing.T) {
	listenOnly := `{"display_name":"scout","tier":"A","capabilities":["messages.read","voice.join"],"channels":[{"channel_id":9,"permissions":["read","voice_listen"]}]}`
	noVoice := `{"display_name":"scout","tier":"A","capabilities":["messages.read"],"channels":[{"channel_id":9,"permissions":["read"]}]}`
	joinOnly := `{"display_name":"scout","tier":"A","capabilities":["voice.join"]}`
	const everything = "Give agent 4 voice (voice.join; channel 9 voice_listen and voice_talk)?"
	for _, tt := range []struct {
		name     string
		stored   string // "" is a 404
		getFails int    // the status the stored manifest is refused with
		manifest string
		yes      bool
		answer   *string // nil is a pipe
		wantAsk  string
		wantSay  bool
		wantErr  string
	}{
		{name: "yes", manifest: voiceTestManifest, answer: ptr("y"), wantAsk: everything, wantSay: true},
		{name: "no", manifest: voiceTestManifest, answer: ptr("n"), wantAsk: everything, wantSay: true, wantErr: "not confirmed; nothing was written"},
		{name: "an empty answer is no", manifest: voiceTestManifest, answer: ptr(""), wantAsk: everything, wantSay: true, wantErr: "nothing was written"},
		{name: "a pipe", manifest: voiceTestManifest, wantSay: true, wantErr: "or --yes for non-interactive use; nothing was written"},
		{name: "--yes on a pipe", manifest: voiceTestManifest, yes: true, wantSay: true},
		{name: "--yes on a terminal", manifest: voiceTestManifest, yes: true, answer: ptr("n"), wantSay: true},
		{name: "voice.join alone", manifest: joinOnly, answer: ptr("y"), wantAsk: "Give agent 4 voice (voice.join)?", wantSay: true},
		{name: "one more grant", stored: listenOnly, manifest: voiceTestManifest, answer: ptr("y"), wantAsk: "Give agent 4 voice (channel 9 voice_talk)?", wantSay: true},
		{name: "a stored manifest nobody can read", getFails: http.StatusInternalServerError, manifest: voiceTestManifest, answer: ptr("y"), wantAsk: everything, wantSay: true},
		{name: "may not read it", getFails: http.StatusForbidden, manifest: voiceTestManifest, yes: true, wantErr: "forbidden"},
		{name: "already held", stored: voiceTestManifest, manifest: voiceTestManifest},
		{name: "taken away", stored: voiceTestManifest, manifest: noVoice},
		{name: "no voice", manifest: noVoice},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			var puts int
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/principals/4/manifest" {
					t.Errorf("request to %s", r.URL.Path)
				}
				manifest := func(body []byte) schema.AgentManifestV1 {
					var m schema.AgentManifestV1
					if err := json.Unmarshal(body, &m); err != nil {
						t.Error(err)
					}
					return m
				}
				switch {
				case r.Method == http.MethodPut:
					puts++
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					_ = json.NewEncoder(w).Encode(schema.PutAgentManifestResponseV1{Manifest: manifest(body)})
				case tt.getFails == http.StatusForbidden:
					writeAPIError(w, http.StatusForbidden, "forbidden")
				case tt.getFails != 0:
					writeAPIError(w, tt.getFails, "internal_error")
				case tt.stored == "":
					writeAPIError(w, http.StatusNotFound, "manifest_not_found")
				default:
					_ = json.NewEncoder(w).Encode(schema.GetAgentManifestResponseV1{Manifest: manifest([]byte(tt.stored))})
				}
			}))
			t.Cleanup(ts.Close)

			path := filepath.Join(t.TempDir(), "manifest.json")
			if err := os.WriteFile(path, []byte(tt.manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"admin", "manifest", "put", "4", "--file", path, "--server", ts.URL}
			if tt.yes {
				args = append(args, "--yes")
			}
			var stdin io.Reader = strings.NewReader("y\n")
			if tt.answer != nil {
				stdin, _ = fakeTerminalInput(t, nil, []string{*tt.answer})
			}
			var stdout, stderr bytes.Buffer
			err := RunWithStdin(context.Background(), args, stdin, &stdout, &stderr, "vtest")
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if tt.wantErr == "" && puts != 1 || tt.wantErr != "" && puts != 0 {
				t.Errorf("%d writes sent", puts)
			}
			if got := strings.Contains(stderr.String(), agentVoiceDisclosure); got != tt.wantSay {
				t.Errorf("disclosure shown = %v, want %v; stderr %q", got, tt.wantSay, stderr.String())
			}
			if tt.wantAsk == "" && strings.Contains(stderr.String(), "Give agent") || !strings.Contains(stderr.String(), tt.wantAsk) {
				t.Errorf("stderr = %q, want the question %q", stderr.String(), tt.wantAsk)
			}
			if strings.Contains(stdout.String(), agentVoiceDisclosure) {
				t.Errorf("stdout = %q, want the disclosure on standard error only", stdout.String())
			}
		})
	}
}

// TestManifestPutAsksAgainWhenVoiceChanged: voice somebody takes away while
// the question stands is not added again by the yes to a smaller question.
func TestManifestPutAsksAgainWhenVoiceChanged(t *testing.T) {
	listen := schema.AgentManifestV1{Capabilities: []schema.Capability{schema.CapabilityVoiceJoin},
		Channels: []schema.ChannelGrant{{ChannelID: 9, Permissions: []schema.ChannelPermission{schema.ChannelPermissionVoiceListen}}}}
	const first, second = "Give agent 4 voice (channel 9 voice_talk)?", "Give agent 4 voice (voice.join; channel 9 voice_listen and voice_talk)?"
	for _, tt := range []struct {
		name    string
		answers []string
		wantPut int
	}{
		{"yes to both", []string{"y", "y"}, 1},
		{"no to the second", []string{"y", "n"}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			var gets, puts int
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					puts++
					_ = json.NewEncoder(w).Encode(schema.PutAgentManifestResponseV1{})
					return
				}
				gets++
				stored := listen
				if gets > 1 {
					stored = schema.AgentManifestV1{}
				}
				_ = json.NewEncoder(w).Encode(schema.GetAgentManifestResponseV1{Manifest: stored})
			}))
			t.Cleanup(ts.Close)
			path := filepath.Join(t.TempDir(), "manifest.json")
			if err := os.WriteFile(path, []byte(voiceTestManifest), 0o600); err != nil {
				t.Fatal(err)
			}
			stdin, _ := fakeTerminalInput(t, nil, tt.answers)
			var stdout, stderr bytes.Buffer
			err := RunWithStdin(context.Background(), []string{"admin", "manifest", "put", "4", "--file", path, "--server", ts.URL}, stdin, &stdout, &stderr, "vtest")
			if puts != tt.wantPut || (err == nil) != (tt.wantPut == 1) {
				t.Errorf("%d writes, error %v; want %d", puts, err, tt.wantPut)
			}
			if got := stderr.String(); strings.Count(got, "Give agent") != 2 || !strings.Contains(got, first) || !strings.Contains(got, second) {
				t.Errorf("stderr = %q, want both questions, once each", got)
			}
		})
	}
}

// TestAgentVoiceDisclosureWording: the sentence is the design's.
func TestAgentVoiceDisclosureWording(t *testing.T) {
	const want = "This agent will hear and see everything in this channel's voice, including cameras and screen shares, and may keep it."
	if agentVoiceDisclosure != want {
		t.Errorf("disclosure = %q, want %q", agentVoiceDisclosure, want)
	}
}

// TestManifestPutVoiceAgainstConchd: the write as conchd answers it. The
// owner's is stored; an operator who is neither one nor the sponsor is told who
// may.
func TestManifestPutVoiceAgainstConchd(t *testing.T) {
	e := newAdminEnv(t)
	for _, args := range [][]string{
		{"channel", "create", "general"},
		{"principal", "create", "--kind", "agent", "scout"},
		{"principal", "role", fmt.Sprint(e.memberID), "operator"},
	} {
		if _, _, err := e.admin(t, e.operatorToken, "", args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	manifest := strings.ReplaceAll(voiceTestManifest, `"channel_id":9`, `"channel_id":1`)
	_, _, err := e.admin(t, e.memberToken, manifest, "manifest", "put", "3", "--yes")
	if err == nil || !strings.Contains(err.Error(), "only an owner or the agent's sponsor may widen its manifest") {
		t.Errorf("an operator's write = %v, want it told who may", err)
	}
	stdout, stderr, err := e.admin(t, e.operatorToken, manifest, "manifest", "put", "3", "--yes")
	if err != nil || stdout != "stored manifest for principal 3\n" || !strings.Contains(stderr, agentVoiceDisclosure) {
		t.Errorf("the owner's write = %q, %q, %v", stdout, stderr, err)
	}
}

// TestManifestGetShowsSuspendedVoice: the camera and the screen share of one
// voice_talk are suspended each for itself (issue #3247), and each is shown
// with its reason, beside what is suspended whole.
func TestManifestGetShowsSuspendedVoice(t *testing.T) {
	talk := schema.SuspendedGrantV1{ChannelID: 9, ChannelPermission: schema.ChannelPermissionVoiceTalk}
	because := func(g schema.SuspendedGrantV1, r schema.SuspendedGrantReason) schema.SuspendedGrantV1 {
		g.Reason = r
		return g
	}
	for _, tt := range []struct {
		name string
		list []schema.SuspendedGrantV1
		want string
	}{
		{"the camera", []schema.SuspendedGrantV1{because(talk, schema.SuspendedGrantSponsorLacksUseCamera)},
			"channel:9/voice_talk(sponsor_lacks_use_camera)"},
		{"the camera and the share", []schema.SuspendedGrantV1{
			because(talk, schema.SuspendedGrantSponsorLacksUseCamera), because(talk, schema.SuspendedGrantSponsorLacksShareScreen)},
			"channel:9/voice_talk(sponsor_lacks_use_camera),channel:9/voice_talk(sponsor_lacks_share_screen)"},
		{"voice", []schema.SuspendedGrantV1{
			because(talk, schema.SuspendedGrantSponsorLacksUseVoice), {Capability: schema.CapabilityVoiceJoin, Reason: schema.SuspendedGrantSponsorLacksUseVoice}},
			"channel:9/voice_talk(sponsor_lacks_use_voice),capability:voice.join(sponsor_lacks_use_voice)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := suspendedNames(tt.list); got != tt.want {
				t.Errorf("suspended %q, want %q", got, tt.want)
			}
		})
	}
}

// TestAIAdminManifestHasNoVoice: `admin ai-admin create` writes a manifest of
// its own, without asking about voice, so that manifest must hold none.
func TestAIAdminManifestHasNoVoice(t *testing.T) {
	req, err := aiAdminRequest(aiAdminOpts{grant: string(schema.PermManageMembers)}, "helper", 7)
	if err != nil {
		t.Fatal(err)
	}
	if added := addedAgentVoice(schema.AgentManifestV1{}, req); len(added) != 0 {
		t.Errorf("the AI administrator's manifest holds voice: %q", added)
	}
}
