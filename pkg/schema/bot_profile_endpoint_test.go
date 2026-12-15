package schema_test

import (
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/translate"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestNormalizeBotEndpointMatchesTranslate pins design §2.1: a bot's
// provider_endpoint is normalized with translate.NormalizeEndpoint's rules.
// That package imports this one, so pkg/schema has its own copy; this test,
// in the external test package, holds the two to the same answer on every
// case, accepted or refused.
func TestNormalizeBotEndpointMatchesTranslate(t *testing.T) {
	cases := []string{
		"http://ollama.internal:11434",
		"http://ollama.internal:11434/",
		"HTTP://Ollama.Internal:11434/api",
		"  https://api.example/v1  ",
		"https://api.example:443/v1",
		"http://api.example:80/",
		"http://api.example:8080/a%20b",
		"http://[::1]:11434/",
		"http://[::1]/",
		"http://[FE80::1]:443/",
		"https://api.example/v1?key=sk-secret",
		"https://api.example/v1?",
		"https://user:pass@api.example/",
		"https://user@api.example/",
		"https://api.example/#frag",
		"http:api.example",
		"ftp://api.example/",
		"/relative/path",
		"",
		"http:///nohost",
		"http://%zz/",
		"http://h/" + strings.Repeat("a", schema.MaxBotEndpointBytes),
	}
	// Excluded from the comparison, where the two deliberately differ until
	// issue #2962 fixes translate: an empty fragment (a bare "#"), which
	// translate.NormalizeEndpoint accepts and NormalizeBotEndpoint refuses.
	for _, raw := range []string{"https://api.example/v1#", "http://ollama.internal:11434/#"} {
		if got, err := schema.NormalizeBotEndpoint(raw); err == nil {
			t.Errorf("NormalizeBotEndpoint(%q) = %q, want a refusal of the empty fragment", raw, got)
		}
	}
	for _, raw := range cases {
		want, wantErr := translate.NormalizeEndpoint(raw)
		got, gotErr := schema.NormalizeBotEndpoint(raw)
		if (wantErr == nil) != (gotErr == nil) || got != want {
			t.Errorf("NormalizeBotEndpoint(%q) = %q, %v; translate.NormalizeEndpoint = %q, %v", raw, got, gotErr, want, wantErr)
		}
	}
}
