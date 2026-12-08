package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestScanLogsRejectsUnregisteredSecrets(t *testing.T) {
	secrets := []struct {
		name, label, prefix string
		payloadBytes        int
	}{
		{"recovery code", "a recovery code", schema.RecoveryCodePrefix, schema.RecoveryCodeBytes},
		{"reset link", "a sign-in or reset link secret", schema.SignInLinkCodePrefix, schema.SignInLinkCodeRandomBytes},
		{"bearer", "a bearer token", schema.CredentialTokenPrefix, schema.CredentialTokenRandomBytes},
		{"setup token", "a setup token", schema.SetupTokenPrefix, schema.SetupTokenRandomBytes},
		{"WebSocket ticket", "a WebSocket ticket", schema.WSTicketPrefix, schema.WSTicketRandomBytes},
		{"invite code", "an invite code", schema.InviteCodePrefix, schema.InviteCodeRandomBytes},
		{"pending login challenge", "a pending login challenge", schema.PendingLoginPrefix, schema.PendingLoginRandomBytes},
	}
	for _, secret := range secrets {
		t.Run(secret.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conchd.log")
			h := harness{logs: []namedFile{{"conchd's log", path}}}
			length := base64.RawURLEncoding.EncodedLen(secret.payloadBytes)
			token := secret.prefix + strings.Repeat("A", length)
			want := "secret leak: " + secret.label + " appears in conchd's log"
			tests := []struct {
				name, text, wantError string
			}{
				{"hyphen", "value=" + token + "-", want},
				{"underscore", "value=" + token + "_foo", want},
				{"alphanumeric", "value=" + token + "abc", want},
				{"whitespace", "value=" + token + "\n", want},
				{"punctuation", "value=" + token + ".", want},
				{"end of text", "value=" + token, want},
				{"encoded delimiter", "value%3D" + token + "\n", want},
				{"adjacent text on both ends", "before" + token + "after", want},
				// B has nonzero unused bits at the token's final position.
				{"longer identifier", "value=" + secret.prefix + strings.Repeat("B", length) + "_longer", ""},
				{"ordinary log", "recovery request refused", ""},
			}
			// Every final character a real encoding can end on, followed by text.
			payload := make([]byte, secret.payloadBytes)
			for b := 0; b < 256; b++ {
				payload[len(payload)-1] = byte(b)
				real := secret.prefix + base64.RawURLEncoding.EncodeToString(payload)
				tests = append(tests, struct{ name, text, wantError string }{fmt.Sprintf("final byte %d", b), "value=" + real + "_x", want})
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					if err := os.WriteFile(path, []byte(tt.text), 0o600); err != nil {
						t.Fatal(err)
					}
					err := h.scanLogs()
					if tt.wantError == "" {
						if err != nil {
							t.Error("ordinary log output was rejected")
						}
					} else if err == nil || err.Error() != tt.wantError {
						t.Error("scanLogs did not report a label-only leak")
					}
				})
			}
		})
	}
}

func TestHostCommandScansStderr(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conchd")
	// #nosec G306 -- a test stand-in in a private directory must be executable.
	if err := os.WriteFile(path, []byte(`#!/bin/sh
printf '%s\n' "$FAKE_STDOUT"
printf '%s\n' "$FAKE_STDERR" >&2
exit "$FAKE_STATUS"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	token := schema.SetupTokenPrefix + strings.Repeat("A", schema.SetupTokenLength-len(schema.SetupTokenPrefix))
	for _, tt := range []struct {
		name, command, stderr, status, wantError string
	}{
		{"allowed on stdout", "setup", "setup token issued", "0", ""},
		{"leak on success", "setup", token, "0", "secret leak: a setup token appears in conchd operator setup stderr"},
		{"leak on failure", "recover", "value%3D" + token, "1", "secret leak: a setup token appears in conchd operator recover stderr"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &harness{conchd: path, secrets: map[string]string{}}
			p := &conchdProc{env: []string{"FAKE_STDOUT=" + token, "FAKE_STDERR=" + tt.stderr, "FAKE_STATUS=" + tt.status}}
			out, err := p.hostCommand(h, tt.command)
			if tt.wantError == "" {
				if err != nil || out != token {
					t.Fatal("the setup token was not accepted on stdout")
				}
			} else if err == nil || err.Error() != tt.wantError || out != "" {
				t.Error("the host command did not report a label-only stderr leak")
			}
		})
	}
}
