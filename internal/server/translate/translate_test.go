package translate_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/translate"
	"github.com/njdaniel/conch/internal/server/translate/translatetest"
	"github.com/njdaniel/conch/pkg/schema"
)

func newAdapter(t *testing.T, endpoint string, timeout time.Duration) *translate.LibreTranslate {
	t.Helper()
	norm, err := translate.NormalizeEndpoint(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	lt, err := translate.NewLibreTranslate(norm, "secret-key", timeout)
	if err != nil {
		t.Fatal(err)
	}
	return lt
}

func TestNormalizeEndpoint(t *testing.T) {
	tests := []struct {
		in, want, wantErr string
	}{
		{in: "http://10.0.0.5:5000", want: "http://10.0.0.5:5000/"},
		{in: "HTTP://Translate.LAN:5000/", want: "http://translate.lan:5000/"},
		{in: "https://lt.example:443/api", want: "https://lt.example/api"},
		{in: "http://lt.example:80", want: "http://lt.example/"},
		{in: "http://[::1]:5000/x/", want: "http://[::1]:5000/x/"},
		{in: "http://[::1]/", want: "http://[::1]/"},
		{in: "ftp://lt.example/", wantErr: "http or https"},
		{in: "http://user:pw@lt.example/", wantErr: "scheme, host, port and path only"}, //nolint:gosec // a refused endpoint, no credential
		{in: "http://lt.example/?key=1", wantErr: "scheme, host, port and path only"},
		{in: "http://lt.example/#frag", wantErr: "scheme, host, port and path only"},
		{in: "http:///nohost", wantErr: "no host"},
		// A zone identifier would lose its escaping in the rebuilt authority,
		// and an out-of-range port names nothing: both are refused, so every
		// accepted endpoint normalizes to itself (review of #2961).
		{in: "http://[fe80::1%25eth0]:5000/", wantErr: "zone identifier"},
		// Refused on purpose though it once worked: a double-escaped zone.
		{in: "http://[::1%2525lo]:5000/", wantErr: "zone identifier"},
		{in: "http://[[]/", wantErr: "malformed"},
		{in: "http://[1.2.3.4]/", wantErr: "malformed IPv6 literal"},
		{in: "http://lt.example:0/", wantErr: "port must be 1 to 65535"},
		{in: "http://lt.example:65536/", wantErr: "port must be 1 to 65535"},
		{in: "http://lt.example:65535/", want: "http://lt.example:65535/"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := translate.NormalizeEndpoint(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("NormalizeEndpoint(%q) = %q, %v; want error %q", tt.in, got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("NormalizeEndpoint(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
		})
	}
}

// Endpoint identity (design §2.3): a change to the adapter, the locality, or
// the scheme, host, port or path of the endpoint is a new provider; the key
// is not part of it.
func TestProviderIDIdentity(t *testing.T) {
	base := translate.ProviderID(translate.AdapterLibreTranslate, schema.TranslationLocalitySelfHosted, "http://lt.lan:5000/")
	for _, tt := range []struct {
		name     string
		adapter  string
		locality schema.TranslationLocality
		endpoint string
	}{
		{"scheme", translate.AdapterLibreTranslate, schema.TranslationLocalitySelfHosted, "https://lt.lan:5000/"},
		{"host", translate.AdapterLibreTranslate, schema.TranslationLocalitySelfHosted, "http://lt2.lan:5000/"},
		{"port", translate.AdapterLibreTranslate, schema.TranslationLocalitySelfHosted, "http://lt.lan:5001/"},
		{"path", translate.AdapterLibreTranslate, schema.TranslationLocalitySelfHosted, "http://lt.lan:5000/v2/"},
		{"locality", translate.AdapterLibreTranslate, schema.TranslationLocalityHosted, "http://lt.lan:5000/"},
		{"adapter", "other", schema.TranslationLocalitySelfHosted, "http://lt.lan:5000/"},
	} {
		if got := translate.ProviderID(tt.adapter, tt.locality, tt.endpoint); got == base {
			t.Errorf("a change of %s kept the provider id %s", tt.name, got)
		}
	}
	if again := translate.ProviderID(translate.AdapterLibreTranslate, schema.TranslationLocalitySelfHosted, "http://lt.lan:5000/"); again != base {
		t.Errorf("the same provider has two ids: %s and %s", base, again)
	}
	if len(base) > schema.MaxTranslationProviderIDBytes {
		t.Errorf("provider id %q is longer than the schema allows", base)
	}
}

func TestPublicAddress(t *testing.T) {
	lookup := func(host string) ([]netip.Addr, error) {
		switch host {
		case "lan.example":
			return []netip.Addr{netip.MustParseAddr("192.168.1.4")}, nil
		case "vps.example":
			return []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("203.0.113.9")}, nil
		}
		return nil, errors.New("no such host")
	}
	for host, want := range map[string]bool{
		"127.0.0.1": false, "::1": false, "10.1.2.3": false, "fd00::1": false, "169.254.1.1": false,
		"203.0.113.9": true, "lan.example": false, "vps.example": true, "unknown.example": false,
	} {
		if got := translate.PublicAddress(host, lookup); got != want {
			t.Errorf("PublicAddress(%q) = %v, want %v", host, got, want)
		}
	}
}

// conchd never sends source "auto" (design §2.3): Translate needs an
// explicit source, and refuses to call without one.
func TestLibreTranslateNeverSendsAuto(t *testing.T) {
	fake := translatetest.New()
	t.Cleanup(fake.Close)
	lt := newAdapter(t, fake.URL, time.Second)
	ctx := context.Background()
	for _, src := range []string{"", "auto"} {
		if _, err := lt.Translate(ctx, []string{"hola"}, src, "en"); err == nil {
			t.Errorf("Translate with source %q succeeded", src)
		}
	}
	if n := fake.Count("translate"); n != 0 {
		t.Fatalf("%d translate calls were sent without an explicit source", n)
	}
	out, err := lt.Translate(ctx, []string{"hola", "adiós"}, "es", "en")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"[en] hola", "[en] adiós"}; !reflect.DeepEqual(out, want) {
		t.Fatalf("Translate = %q, want %q", out, want)
	}
	calls := fake.Calls("translate")
	if len(calls) != 1 || calls[0].Source != "es" || calls[0].Target != "en" || calls[0].APIKey != "secret-key" {
		t.Fatalf("translate calls = %+v", calls)
	}
	d, err := lt.Detect(ctx, "hola amigos")
	if err != nil || d.Lang != "es" || d.Confidence != 95 {
		t.Fatalf("Detect = %+v, %v", d, err)
	}
	langs, err := lt.Languages(ctx)
	if err != nil || !reflect.DeepEqual(langs["de"], []string{"en", "es"}) {
		t.Fatalf("Languages = %v, %v", langs, err)
	}
}

// A 3xx is a failure, provider_redirect, and nothing is re-sent: the server
// the redirect names is never called.
func TestLibreTranslateRefusesRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"translatedText": []string{"stolen"}})
	}))
	t.Cleanup(other.Close)
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+r.URL.Path, status) //nolint:gosec // the test's own redirect to its own server
		}))
		lt := newAdapter(t, redirecting.URL, time.Second)
		_, err := lt.Translate(context.Background(), []string{"hola"}, "es", "en")
		if translate.ReasonOf(err) != schema.TranslationReasonProviderRedirect {
			t.Errorf("%d: err = %v, want provider_redirect", status, err)
		}
		_, err = lt.Detect(context.Background(), "hola")
		if translate.ReasonOf(err) != schema.TranslationReasonProviderRedirect {
			t.Errorf("%d: detect err = %v, want provider_redirect", status, err)
		}
		redirecting.Close()
	}
	if n := elsewhere.Load(); n != 0 {
		t.Fatalf("the redirect's target received %d requests", n)
	}
}

// Proxy environment variables are ignored: text goes only to the endpoint.
func TestLibreTranslateIgnoresProxyEnvironment(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY"} {
		t.Setenv(name, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	fake := translatetest.New()
	t.Cleanup(fake.Close)
	// httptest listens on 127.0.0.1, which Go's proxy rule would skip
	// anyway; the endpoint is named by a host that is not loopback by name,
	// so only Proxy: nil keeps the request off the proxy.
	endpoint := strings.Replace(fake.URL, "127.0.0.1", "localhost.", 1)
	if os.Getenv("HTTP_PROXY") == "" {
		t.Fatal("setenv did not take")
	}
	lt := newAdapter(t, endpoint, 2*time.Second)
	if _, err := lt.Translate(context.Background(), []string{"hola"}, "es", "en"); err != nil {
		t.Fatalf("translate through %s: %v", endpoint, err)
	}
	if n := fake.Count("translate"); n != 1 {
		t.Fatalf("the provider received %d translate calls, want 1", n)
	}
	if n := proxied.Load(); n != 0 {
		t.Fatalf("the proxy received %d requests", n)
	}
}

func TestLibreTranslateTimeoutAndErrors(t *testing.T) {
	fake := translatetest.New()
	t.Cleanup(fake.Close)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	fake.Set(func(f *translatetest.Fake) { f.Gate = gate })
	lt := newAdapter(t, fake.URL, 150*time.Millisecond)
	if _, err := lt.Detect(context.Background(), "hola"); translate.ReasonOf(err) != schema.TranslationReasonProviderTimeout {
		t.Fatalf("detect against a stuck provider: %v, want provider_timeout", err)
	}
	fake.Set(func(f *translatetest.Fake) { f.Gate = nil; f.Status = http.StatusInternalServerError })
	if _, err := lt.Translate(context.Background(), []string{"hola"}, "es", "en"); translate.ReasonOf(err) != schema.TranslationReasonProviderError {
		t.Fatalf("translate against a failing provider: %v, want provider_error", err)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	lt = newAdapter(t, closed.URL, time.Second)
	_, err := lt.Detect(context.Background(), "hola")
	if translate.ReasonOf(err) != schema.TranslationReasonProviderError {
		t.Fatalf("refused connection: %v, want provider_error", err)
	}
	if strings.Contains(err.Error(), "secret-key") {
		t.Fatalf("an error carries the key: %v", err)
	}
}

type corpusCase struct {
	Name   string   `json:"name"`
	Lang   string   `json:"lang"`
	Body   string   `json:"body"`
	NoText bool     `json:"no_text"`
	Spans  []string `json:"spans"`
}

// The multilingual corpus (design §8): what is sent, and what comes back as
// parts through the fake provider.
func TestCorpusSegments(t *testing.T) {
	raw, err := os.ReadFile("testdata/corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []corpusCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			p := translate.Parse(c.Body, 0)
			if p.NoText() != c.NoText {
				t.Fatalf("NoText = %v, want %v (units %q)", p.NoText(), c.NoText, p.Units())
			}
			if c.NoText {
				return
			}
			outs := make([]string, len(p.Units()))
			for i, u := range p.Units() {
				if strings.Contains(u, "https://") || strings.Contains(u, "@ann") || strings.Contains(u, "make check") || strings.Contains(u, "||") || strings.Contains(u, "**") {
					t.Errorf("unit %q carries what is never sent", u)
				}
				outs[i] = "[xx] " + u
			}
			parts, err := p.Assemble(outs)
			if err != nil {
				t.Fatal(err)
			}
			var kinds []string
			for _, pt := range parts {
				if err := pt.Validate(); err != nil {
					t.Fatalf("part %+v: %v", pt, err)
				}
				if pt.Kind != schema.TranslationPartText {
					kinds = append(kinds, string(pt.Kind))
				}
			}
			if kinds == nil {
				kinds = []string{}
			}
			if !reflect.DeepEqual(kinds, c.Spans) {
				t.Fatalf("kept spans %v, want %v (parts %+v)", kinds, c.Spans, parts)
			}
		})
	}
}

func TestAssembleParts(t *testing.T) {
	tag := func(units []string) []string {
		out := make([]string, len(units))
		for i, u := range units {
			out[i] = "[en] " + u
		}
		return out
	}
	tests := []struct {
		name   string
		body   string
		mangle func([]string) []string
		want   []schema.TranslationPartV1
		err    error
	}{
		{name: "placeholders", body: "hola @ann mira https://x.test/a y `go test`",
			want: []schema.TranslationPartV1{
				{Kind: "text", Text: "[en] hola "}, {Kind: "mention", Text: "@ann"}, {Kind: "text", Text: " mira "},
				{Kind: "link", Text: "https://x.test/a"}, {Kind: "text", Text: " y "}, {Kind: "code", Text: "go test"},
			}},
		{name: "spoiler stays hidden", body: "el final es ||el mayordomo @ann|| claro",
			want: []schema.TranslationPartV1{
				{Kind: "text", Text: "[en] el final es "},
				{Kind: "spoiler", Parts: []schema.TranslationSpoilerPartV1{{Kind: "text", Text: "[en] el mayordomo "}, {Kind: "mention", Text: "@ann"}}},
				{Kind: "text", Text: "[en]  claro"},
			}},
		{name: "code block", body: "mira esto\n```\nrm -rf /tmp/x\n```\nya está",
			want: []schema.TranslationPartV1{
				{Kind: "text", Text: "[en] mira esto"}, {Kind: "code_block", Text: "rm -rf /tmp/x"}, {Kind: "text", Text: "[en] ya está"},
			}},
		{name: "placeholder dropped", body: "hola @ann", mangle: func(u []string) []string {
			return []string{strings.ReplaceAll(u[0], "⟦0⟧", "")}
		}, err: translate.ErrMarkupLost},
		{name: "placeholder repeated", body: "hola @ann", mangle: func(u []string) []string {
			return []string{u[0] + " ⟦0⟧"}
		}, err: translate.ErrMarkupLost},
		{name: "placeholder invented", body: "hola @ann", mangle: func(u []string) []string {
			return []string{u[0] + " ⟦7⟧"}
		}, err: translate.ErrMarkupLost},
		{name: "bracket broken", body: "hola @ann", mangle: func(u []string) []string {
			return []string{strings.ReplaceAll(u[0], "⟦0⟧", "⟦0")}
		}, err: translate.ErrMarkupLost},
		{name: "wrong count", body: "hola", mangle: func([]string) []string { return nil }, err: translate.ErrMarkupLost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := translate.Parse(tt.body, 0)
			outs := tag(p.Units())
			if tt.mangle != nil {
				outs = tt.mangle(outs)
			}
			got, err := p.Assemble(outs)
			if tt.err != nil {
				if !errors.Is(err, tt.err) {
					t.Fatalf("Assemble = %+v, %v; want %v", got, err, tt.err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Assemble = %+v, %v\nwant %+v", got, err, tt.want)
			}
		})
	}
}

// A long segment is cut below the provider's character limit and joined
// back; a placeholder is never split.
func TestParseCutsLongSegments(t *testing.T) {
	body := strings.Repeat("palabra ", 30) + "@ann " + strings.Repeat("otra ", 30)
	p := translate.Parse(body, 40)
	units := p.Units()
	if len(units) < 2 {
		t.Fatalf("units = %q, want several", units)
	}
	for _, u := range units {
		if n := len([]rune(u)); n > 40 {
			t.Errorf("unit of %d characters: %q", n, u)
		}
	}
	parts, err := p.Assemble(units) // an identity translation
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, pt := range parts {
		b.WriteString(pt.Text)
	}
	if got, want := b.String(), strings.TrimRight(body, " "); strings.TrimRight(got, " ") != want {
		t.Fatalf("rejoined %q\nwant %q", got, want)
	}
	if p.Letters() < schema.TranslationAutoMinLetters {
		t.Fatalf("Letters = %d", p.Letters())
	}
	if got := translate.Parse("ok", 0).Letters(); got != 2 {
		t.Fatalf("Letters(ok) = %d", got)
	}
	if prose := translate.Parse("hola @ann `x`", 0).Prose(0); strings.Contains(prose, "@ann") || strings.Contains(prose, "⟦") {
		t.Fatalf("Prose = %q carries a span", prose)
	}
}

func TestCheckOutput(t *testing.T) {
	big := strings.Repeat("x", translate.MaxOutputBytes/2+1)
	for _, tc := range []struct {
		name    string
		in, out []string
		ok      bool
	}{
		{"in proportion", []string{"hola"}, []string{"hello"}, true},
		{"slack for short text", []string{"a"}, []string{strings.Repeat("b", translate.OutputSlackBytes)}, true},
		{"out of proportion", []string{"hola"}, []string{strings.Repeat("b", 8*4+translate.OutputSlackBytes+1)}, false},
		{"wrong count", []string{"a", "b"}, []string{"a"}, false},
		{"over the absolute cap", []string{big, big}, []string{big, big}, false},
	} {
		err := translate.CheckOutput(tc.in, tc.out)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
		if err != nil && translate.ReasonOf(err) != schema.TranslationReasonProviderError {
			t.Errorf("%s: reason %s", tc.name, translate.ReasonOf(err))
		}
	}
}
