package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
)

// server-mute, server-unmute and server-mutes against conchd's own handler
// (issue #3608): the commands and the routes agree, a repeat succeeds, and the
// server's refusals reach the user in the command's words. No LiveKit is
// needed: the mute is saved all the same.
func TestVoiceServerMuteCommandsAgainstConchd(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	channel, err := st.CreateChannel(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string, manages bool) (store.Principal, string) {
		t.Helper()
		p, err := st.CreatePrincipal(ctx, store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		_, token, err := st.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PutChannelMember(ctx, "system", channel.ID, p.ID, 0, nil, &manages); err != nil {
			t.Fatal(err)
		}
		return p, token
	}
	alice, aliceTok := mk("alice", true)
	bob, bobTok := mk("bob", false)
	srv := httptest.NewServer(server.New(server.Config{DataDir: t.TempDir(), Version: "test"}, st).Handler())
	t.Cleanup(srv.Close)
	id := func(p store.Principal) string { return fmt.Sprint(p.ID) }

	mutedBob := "principal " + id(bob) + " is muted for everyone in the voice of general"
	steps := []struct {
		name    string
		token   string
		args    []string
		wantOut string // a prefix
		wantErr string
	}{
		{"nobody yet", aliceTok, []string{"server-mutes", "general"}, "nobody is muted by a moderator", ""},
		{"a manager mutes", aliceTok, []string{"server-mute", "general", id(bob)}, mutedBob, ""},
		{"again", aliceTok, []string{"server-mute", "general", id(bob)}, mutedBob, ""},
		{"listed", aliceTok, []string{"server-mutes", "general"}, id(bob) + " bob muted-by " + id(alice) + " at ", ""},
		{"a member may not lift it", bobTok, []string{"server-unmute", "general", id(bob)}, "", "the server does not allow this"},
		{"nor mute", bobTok, []string{"server-mute", "general", id(alice)}, "", "the server does not allow"},
		{"nor read the list", bobTok, []string{"server-mutes", "general"}, "", "the server does not allow"},
		{"a person who is not there", aliceTok, []string{"server-mute", "general", "987654"}, "", "no such person"},
		{"a channel that is not there", aliceTok, []string{"server-mute", "nowhere", id(bob)}, "", "no such channel"},
		{"lifted", aliceTok, []string{"server-unmute", "general", id(bob)}, "principal " + id(bob) + " has no moderator's mute", ""},
		{"lifted again", aliceTok, []string{"server-unmute", "general", id(bob)}, "principal " + id(bob) + " has no moderator's mute", ""},
		{"and gone from the list", aliceTok, []string{"server-mutes", "general"}, "nobody is muted by a moderator", ""},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", step.token)
			args := append(append([]string{"voice"}, step.args...), "--server", srv.URL)
			stdout, stderr, err := runCLI(t, "", args...)
			if step.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), step.wantErr) || stdout != "" {
					t.Fatalf("stdout = %q, err = %v; want %q", stdout, err, step.wantErr)
				}
				return
			}
			if err != nil || stderr != "" || !strings.HasPrefix(stdout, step.wantOut) || strings.Count(stdout, "\n") != 1 {
				t.Fatalf("stdout = %q, stderr = %q, err = %v; want one line starting %q", stdout, stderr, err, step.wantOut)
			}
		})
	}

	// What a conchd without the routes would answer is told from a refusal:
	// its own mux's answer for a path it does not have.
	t.Run("a path conchd does not have", func(t *testing.T) {
		client, err := NewClient(srv.URL, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		c := client.WithToken(aliceTok)
		err = c.roundTrip(ctx, "probe", http.MethodPut, c.resolve("v1", "channels", "general", "voice", "participants", id(bob), "no-such-route"), nil, &noContent{})
		if !routeMissing(err) {
			t.Fatalf("err = %v, want it read as a missing route", err)
		}
	})
}
