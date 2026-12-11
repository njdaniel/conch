package cli

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// voice mute, unmute and mutes against conchd's own handler (issue #2630):
// the commands and the two routes agree on the wire, a mute is the muter's
// alone, and the server's refusals reach the user in the command's words.
// API parity (CLAUDE.md rule 4): the CLI does nothing here the routes do not.
func TestVoiceMuteCommandsAgainstConchd(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "conch.db")
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mk := func(kind store.PrincipalKind, name string) (store.Principal, string) {
		t.Helper()
		p, err := st.CreatePrincipal(ctx, kind, name)
		if err != nil {
			t.Fatal(err)
		}
		cred, token, err := st.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		// The human fixture tokens stand in for self-made sign-ins.
		if kind == store.PrincipalHuman {
			if _, err := db.ExecContext(ctx, `UPDATE credentials SET self_made = 1 WHERE id = ?`, cred.ID); err != nil {
				t.Fatal(err)
			}
		}
		return p, token
	}
	alice, aliceTok := mk(store.PrincipalHuman, "alice")
	bob, bobTok := mk(store.PrincipalHuman, "bob")
	bot, botTok := mk(store.PrincipalAgent, "bot")
	_, actAs, err := st.CreateCredential(ctx, "system", alice.ID, "act-as", nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(server.Config{DataDir: t.TempDir(), Version: "test"}, st).Handler())
	t.Cleanup(srv.Close)

	// run is one command as the holder of token.
	run := func(t *testing.T, token string, args ...string) (string, error) {
		t.Helper()
		isolateConfig(t)
		t.Setenv("CONCH_TOKEN", token)
		stdout, stderr, err := runCLI(t, "", append(args, "--server", srv.URL)...)
		if stderr != "" {
			t.Errorf("%v: stderr = %q, want none", args, stderr)
		}
		return stdout, err
	}
	id := func(p store.Principal) string { return fmt.Sprint(p.ID) }
	const nobody = "987654"

	steps := []struct {
		name    string
		token   string
		args    []string
		wantOut string
		wantErr string
	}{
		{"alice has muted nobody", aliceTok, []string{"voice", "mutes"}, "you have not muted anyone in voice\n", ""},
		{"act-as cannot read alice's preferences", actAs, []string{"voice", "mutes"}, "", "voice preferences require your own sign-in"},
		{"alice mutes bob", aliceTok, []string{"voice", "mute", id(bob)}, "saved voice mute for principal " + id(bob) + ". Playback changes once your client supports voice preferences.\n", ""},
		{"again changes nothing", aliceTok, []string{"voice", "mute", id(bob)}, "principal " + id(bob) + " was already muted for you in voice\n", ""},
		{"an agent is muted the same way", aliceTok, []string{"voice", "mute", id(bot)}, "saved voice mute for principal " + id(bot) + ". Playback changes once your client supports voice preferences.\n", ""},
		// The server never looks the id up, so an id that is nobody is
		// answered like any other.
		{"so is an id that is nobody", aliceTok, []string{"voice", "mute", nobody}, "saved voice mute for principal " + nobody + ". Playback changes once your client supports voice preferences.\n", ""},
		{"alice lists them in id order", aliceTok, []string{"voice", "mutes"},
			id(bob) + " muted unmute_percent=100\n" + id(bot) + " muted unmute_percent=100\n" + nobody + " muted unmute_percent=100\n", ""},
		{"bob, who is muted, has muted nobody", bobTok, []string{"voice", "mutes"}, "you have not muted anyone in voice\n", ""},
		{"bob unmuting alice changes nothing of hers", bobTok, []string{"voice", "unmute", id(alice)}, "principal " + id(alice) + " is not muted for you in voice\n", ""},
		{"alice cannot mute herself", aliceTok, []string{"voice", "mute", id(alice)}, "", "you cannot mute yourself"},
		{"an agent has no voice preferences", botTok, []string{"voice", "mutes"}, "", "only a person may do this: agents do not use voice"},
		{"nor may it mute", botTok, []string{"voice", "mute", id(alice)}, "", "only a person may do this: agents do not use voice"},
		{"no credential", "", []string{"voice", "mutes"}, "", "not logged in"},
		{"alice unmutes bob", aliceTok, []string{"voice", "unmute", id(bob)}, "saved voice unmute for principal " + id(bob) + " at full volume. Playback changes once your client supports voice preferences.\n", ""},
		{"and the rest are still muted", aliceTok, []string{"voice", "mutes"}, id(bot) + " muted unmute_percent=100\n" + nobody + " muted unmute_percent=100\n", ""},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			stdout, err := run(t, st.token, st.args...)
			if st.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), st.wantErr) {
					t.Fatalf("err = %v, want %q", err, st.wantErr)
				}
				if stdout != "" {
					t.Errorf("stdout = %q, want nothing on a refusal", stdout)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, want exit 0", err)
			}
			if stdout != st.wantOut {
				t.Errorf("stdout = %q, want %q", stdout, st.wantOut)
			}
		})
	}

	// A volume set through the route (as the browser's slider does) is what
	// an unmute by the CLI returns to, and --json is the server's document.
	t.Run("unmute returns to a volume set elsewhere", func(t *testing.T) {
		client, err := NewClient(srv.URL, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		asAlice := client.WithToken(aliceTok)
		if _, err := asAlice.SetVoicePreferences(ctx, schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{{PrincipalID: bob.ID, VolumePercent: 45}}}); err != nil {
			t.Fatal(err)
		}
		if out, err := run(t, aliceTok, "voice", "mute", id(bob)); err != nil || !strings.HasPrefix(out, "saved voice mute for principal "+id(bob)) {
			t.Fatalf("mute = %q, %v", out, err)
		}
		out, err := run(t, aliceTok, "voice", "mutes", "--json")
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(strings.NewReader(out))
		dec.DisallowUnknownFields()
		var doc schema.VoicePreferencesV1
		if err := dec.Decode(&doc); err != nil || doc.Validate() != nil {
			t.Fatalf("--json printed %q (%v)", out, err)
		}
		if len(doc.Volumes) != 1 || doc.Volumes[0] != (schema.VoiceVolumeV1{PrincipalID: bob.ID, VolumePercent: 0, UnmutePercent: 45}) {
			t.Errorf("the document = %+v, want bob muted, returning to 45", doc.Volumes)
		}
		if out, err := run(t, aliceTok, "voice", "unmute", id(bob)); err != nil || out != "saved voice unmute for principal "+id(bob)+" at 45% volume. Playback changes once your client supports voice preferences.\n" {
			t.Errorf("unmute = %q, %v", out, err)
		}
		got, err := asAlice.VoicePreferences(ctx)
		if err != nil || len(got.Volumes) != 1 || got.Volumes[0] != (schema.VoiceVolumeV1{PrincipalID: bob.ID, VolumePercent: 45}) {
			t.Errorf("after the unmute the document = %+v, %v; want bob at 45", got.Volumes, err)
		}
	})
}
