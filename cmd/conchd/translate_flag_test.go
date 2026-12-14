package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/pkg/schema"
)

// The translation flags (issue #2836): off unless --translate-url is given;
// hosted is refused at start until hosted providers ship; the key comes from
// a file and never appears in an error.
func TestParseServeArgsTranslation(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("sekrit-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		check   func(t *testing.T, c server.TranslationConfig)
		wantErr bool
	}{
		{"off by default", nil, nil, func(t *testing.T, c server.TranslationConfig) {
			if c.Configured() || c != (server.TranslationConfig{}) {
				t.Fatalf("config %+v, want zero", c)
			}
		}, false},
		{"off ignores the other flags", []string{"--translate-locality", "hosted"}, nil, func(t *testing.T, c server.TranslationConfig) {
			if c.Configured() {
				t.Fatal("configured")
			}
		}, false},
		{"self hosted with defaults", []string{"--translate-url", "http://127.0.0.1:5000"}, nil, func(t *testing.T, c server.TranslationConfig) {
			if c.Locality != schema.TranslationLocalitySelfHosted || c.MaxChars != server.DefaultTranslateMaxChars ||
				c.CacheTTL != server.DefaultTranslateCacheTTL || c.CacheMaxBytes != server.DefaultTranslateCacheMaxBytes ||
				c.Concurrency != server.DefaultTranslateConcurrency || c.APIKey != "" {
				t.Fatalf("config %+v", c)
			}
		}, false},
		{"from the environment", nil, map[string]string{"CONCHD_TRANSLATE_URL": "http://lt.lan", "CONCHD_TRANSLATE_CACHE_TTL": "48h"},
			func(t *testing.T, c server.TranslationConfig) {
				if c.URL != "http://lt.lan" || c.CacheTTL != 48*time.Hour {
					t.Fatalf("config %+v", c)
				}
			}, false},
		{"the key from its file", []string{"--translate-url", "http://127.0.0.1:5000", "--translate-api-key-file", keyFile}, nil,
			func(t *testing.T, c server.TranslationConfig) {
				if c.APIKey != "sekrit-key" {
					t.Fatal("the key file was not read")
				}
			}, false},
		{"hosted refused", []string{"--translate-url", "https://api.example.com", "--translate-locality", "hosted"}, nil, nil, true},
		{"a bad endpoint", []string{"--translate-url", "ftp://x"}, nil, nil, true},
		{"a missing key file", []string{"--translate-url", "http://127.0.0.1:5000", "--translate-api-key-file", keyFile + ".none"}, nil, nil, true},
		{"a zero limit", []string{"--translate-url", "http://127.0.0.1:5000", "--translate-concurrency", "0"}, nil, nil, true},
		{"an unreadable environment value", nil, map[string]string{"CONCHD_TRANSLATE_MAX_CHARS": "many"}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, k := range []string{"CONCHD_TRANSLATE_URL", "CONCHD_TRANSLATE_CACHE_TTL", "CONCHD_TRANSLATE_MAX_CHARS"} {
				t.Setenv(k, tt.env[k])
			}
			opts, err := parseServeArgs(append([]string{"--data", t.TempDir()}, tt.args...))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), "sekrit") {
				t.Fatal("the key is in an error")
			}
			if err == nil && tt.check != nil {
				tt.check(t, opts.translation)
			}
		})
	}
}
