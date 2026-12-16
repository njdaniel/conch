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
		"http://[fe80::1%25eth0]:8080/",
		"http://[fe80::1%25en0]/",
		"http://[::1%25]/",
		"http://bücher.example/",
		"http://B%C3%9Ccher.example/",
		"http://xn--bcher-kva.example/",
		"http://h:0/",
		"http://h:1/",
		"http://h:65535/",
		"http://h:65536/",
		"http://h:/",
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

// TestNormalizeBotEndpointRoundTrip pins that every endpoint
// NormalizeBotEndpoint accepts normalizes to itself, so a request that
// validates is never stored as a value the stored profile then refuses
// (review of #2961: an IPv6 zone identifier lost its escaping). A zone
// identifier and a port outside 1 to 65535 are refused instead.
func TestNormalizeBotEndpointRoundTrip(t *testing.T) {
	tests := []struct {
		in, want, wantErr string
	}{
		{in: "http://10.0.0.5:11434", want: "http://10.0.0.5:11434/"},
		{in: "http://10.0.0.5:80/", want: "http://10.0.0.5/"},
		{in: "https://10.0.0.5:443/v1", want: "https://10.0.0.5/v1"},
		{in: "http://[::1]:11434/", want: "http://[::1]:11434/"},
		{in: "http://[FE80::1]/", want: "http://[fe80::1]/"},
		{in: "http://[::ffff:10.0.0.5]:8080/", want: "http://[::ffff:10.0.0.5]:8080/"},
		{in: "http://h:1/", want: "http://h:1/"},
		{in: "http://h:65535/", want: "http://h:65535/"},
		{in: "http://h:/", want: "http://h/"},
		{in: "http://bücher.example/", want: "http://bücher.example/"},
		{in: "http://B%C3%9Ccher.example/", want: "http://bücher.example/"},
		{in: "http://xn--bcher-kva.example/api", want: "http://xn--bcher-kva.example/api"},
		{in: "http://h/a%20b", want: "http://h/a%20b"},
		{in: "http://[fe80::1%25eth0]:8080/", wantErr: "zone identifier"},
		{in: "http://[fe80::1%25en0]/", wantErr: "zone identifier"},
		{in: "http://[::1%25]/", wantErr: "zone identifier"},
		{in: "http://[::1%2525lo]:8080/", wantErr: "zone identifier"},
		{in: "http://[[]/", wantErr: "malformed"},
		{in: "http://[1.2.3.4]/", wantErr: "malformed IPv6 literal"},
		{in: "http://h:0/", wantErr: "port must be 1 to 65535"},
		{in: "http://h:65536/", wantErr: "port must be 1 to 65535"},
		{in: "http://h:99999999999999999999/", wantErr: "port must be 1 to 65535"},
		{in: "https://user@api.example/", wantErr: "scheme, host, port and path only"},
		{in: "https://user:pass@[::1]:8080/", wantErr: "scheme, host, port and path only"}, //nolint:gosec // a refused endpoint, no credential
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := schema.NormalizeBotEndpoint(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("NormalizeBotEndpoint(%q) = %q, %v; want error %q", tt.in, got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("NormalizeBotEndpoint(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
			again, err := schema.NormalizeBotEndpoint(got)
			if err != nil || again != got {
				t.Fatalf("NormalizeBotEndpoint(%q) = %q, %v; not a fixed point of its own output %q", got, again, err, got)
			}
		})
	}

	// The fixed-point property over generated inputs: every table input and
	// every malformed authority under each scheme, port and path. Whatever
	// either normalizer accepts must normalize to itself, and the two must
	// agree (translate shares the rules, design §2.1).
	inputs := make([]string, 0, len(tests))
	for _, tt := range tests {
		inputs = append(inputs, tt.in)
	}
	hosts := []string{
		"[[]", "[::1", "::1]", "[]", "[::1]]", "[[::1]]", "[::1]x", "[1.2.3.4]", "[::1%25lo]", "[::1%2525lo]",
		"[fe80::1]", "[::ffff:1.2.3.4]", "::1", "1.2.3.4", "h", "bücher.example",
	}
	for _, scheme := range []string{"http://", "https://"} {
		for _, host := range hosts {
			for _, port := range []string{"", ":", ":80", ":443", ":8080", ":0", ":65536", ":x"} {
				for _, path := range []string{"", "/", "/v1"} {
					inputs = append(inputs, scheme+host+port+path)
				}
			}
		}
	}
	for _, in := range inputs {
		got, err := schema.NormalizeBotEndpoint(in)
		want, wantErr := translate.NormalizeEndpoint(in)
		if (err == nil) != (wantErr == nil) || got != want {
			t.Errorf("NormalizeBotEndpoint(%q) = %q, %v; translate.NormalizeEndpoint = %q, %v", in, got, err, want, wantErr)
		}
		if err != nil {
			continue
		}
		if again, err := schema.NormalizeBotEndpoint(got); err != nil || again != got {
			t.Errorf("NormalizeBotEndpoint(%q) = %q, but NormalizeBotEndpoint(%q) = %q, %v", in, got, got, again, err)
		}
	}
}
