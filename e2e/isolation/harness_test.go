package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestScanLogsRejectsUnregisteredSecrets(t *testing.T) {
	tests := []struct {
		name  string
		label string
		value string
	}{
		{"recovery code", "a recovery code", schema.RecoveryCodePrefix + strings.Repeat("A", base64.RawURLEncoding.EncodedLen(schema.RecoveryCodeBytes))},
		{"reset link", "a sign-in or reset link secret", schema.SignInLinkCodePrefix + strings.Repeat("B", schema.SignInLinkCodeLength-len(schema.SignInLinkCodePrefix))},
		{"bearer", "a bearer token", schema.CredentialTokenPrefix + strings.Repeat("C", schema.CredentialTokenLength-len(schema.CredentialTokenPrefix))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conchd.log")
			h := harness{logs: []namedFile{{"conchd's log", path}}}
			if err := os.WriteFile(path, []byte("recovery request refused\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := h.scanLogs(); err != nil {
				t.Fatalf("ordinary log output was rejected: %v", err)
			}
			if err := os.WriteFile(path, []byte("value="+tt.value+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			want := "secret leak: " + tt.label + " appears in conchd's log"
			if err := h.scanLogs(); err == nil || err.Error() != want {
				t.Errorf("scanLogs did not report the %s leak with a redacted error", tt.name)
			}
		})
	}
}
