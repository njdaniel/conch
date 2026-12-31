package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stopOverlay changes the one line, in a copy, or says why it will not.
func TestStopOverlay(t *testing.T) {
	const head = "package server\n\n// agentVoiceReady is told of here.\n"
	tests := []struct {
		name    string
		files   map[string]string
		gone    bool
		wantErr string
	}{
		{"there once", map[string]string{"agent_voice.go": head + stopLine + "\n", "server.go": "package server\n\nvar on = agentVoiceReady\n"}, false, ""},
		{"gone, but for a comment and a test", map[string]string{"agent_voice.go": head, "a_test.go": "package server\n\nvar x = agentVoiceReady\n"}, true, ""},
		{"gone with its file", map[string]string{"server.go": "package server\n"}, true, ""},
		{"there twice", map[string]string{"agent_voice.go": head + stopLine + "\n" + stopLine + "\n"}, false, "2 times"},
		{"already open", map[string]string{"agent_voice.go": head + stopAjar + "\n"}, false, "0 times"},
		{"written another way", map[string]string{"agent_voice.go": head + "const (\n\tagentVoiceReady = false\n)\n"}, false, "0 times"},
		{"a comment behind it", map[string]string{"agent_voice.go": head + stopLine + " // for now\n"}, false, "0 times"},
		{"a variable now", map[string]string{"agent_voice.go": head + "var agentVoiceReady = false\n"}, false, "0 times"},
		{"moved to another file", map[string]string{"agent_voice.go": head, "voice.go": "package server\n\n" + stopLine + "\n"}, false, "0 times"},
		{"no Go", map[string]string{"agent_voice.go": "agentVoiceReady"}, false, "expected 'package'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, dir := t.TempDir(), t.TempDir()
			server := filepath.Join(repo, "internal", "server")
			if err := os.MkdirAll(server, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, text := range tt.files {
				if err := os.WriteFile(filepath.Join(server, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			overlay, gone, err := stopOverlay(repo, dir)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if gone != tt.gone || (overlay != "") != (tt.wantErr == "" && !tt.gone) {
				t.Errorf("overlay %q, gone %v; want gone %v", overlay, gone, tt.gone)
			}
			for name, text := range tt.files {
				if got, err := os.ReadFile(filepath.Join(server, name)); err != nil || string(got) != text { // #nosec G304 -- this test's own files
					t.Errorf("%s was changed: %q, %v", name, got, err)
				}
			}
			if overlay != "" {
				checkOverlay(t, repo, overlay)
			}
		})
	}
}

// checkOverlay requires the overlay to replace the one file with a copy that
// differs in the one line.
func checkOverlay(t *testing.T, repo, overlay string) {
	t.Helper()
	raw, err := os.ReadFile(overlay) // #nosec G304 -- this test's own file
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Replace map[string]string }
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(repo, filepath.FromSlash(stopFile))
	if len(doc.Replace) != 1 || doc.Replace[original] == "" {
		t.Fatalf("overlay replaces %v, want %s alone", doc.Replace, original)
	}
	want, err := os.ReadFile(original) // #nosec G304 -- this test's own file, or the repository's
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(doc.Replace[original])
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != strings.Replace(string(want), "\n"+stopLine+"\n", "\n"+stopAjar+"\n", 1) || string(got) == string(want) {
		t.Error("the copy differs in more than the one line, or not at all")
	}
}

// The repository as it stands: the harness can build its conchd, or the
// constant is gone. A change of the line that stopOverlay does not understand
// fails here, without LiveKit.
func TestStopOverlayOfThisRepository(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	overlay, gone, err := stopOverlay(repo, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !gone {
		checkOverlay(t, repo, overlay)
	}
}
