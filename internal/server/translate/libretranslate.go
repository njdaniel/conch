package translate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// DefaultTimeout bounds every provider call (design §7: 10 s).
const DefaultTimeout = 10 * time.Second

// maxProviderAnswerBytes bounds what conchd reads of one provider answer.
const maxProviderAnswerBytes = 1 << 20

// LibreTranslate speaks the LibreTranslate HTTP API as libretranslate/app.py
// implements it (design §2.3):
//
//   - GET /languages: [{code, name, targets}], targets per source;
//   - POST /detect {q}: [{language, confidence}], best first, 0–100;
//   - POST /translate {q: [...], source, target, format: "text"}: one
//     translatedText per segment. source is always explicit: with "auto"
//     LibreTranslate detects once over every segment, and an unavailable
//     pair answers 400 with no detection, so "unsupported" and "uncertain"
//     could not be told apart.
//
// The client follows no redirect (a 3xx is a provider_redirect failure and
// nothing is re-sent), reads no proxy from the environment, and times out
// every call. The key goes in the body as api_key and is never logged.
type LibreTranslate struct {
	base   *url.URL
	apiKey string
	client *http.Client
}

// NewLibreTranslate builds the adapter for endpoint (already normalized by
// NormalizeEndpoint) with apiKey ("" for none) and a per-call timeout (zero
// means DefaultTimeout).
func NewLibreTranslate(endpoint, apiKey string, timeout time.Duration) (*LibreTranslate, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("translate: endpoint: %w", err)
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &LibreTranslate{base: u, apiKey: apiKey, client: newClient(timeout)}, nil
}

// newClient is the provider HTTP client: its own transport with no proxy
// (http.DefaultTransport would read HTTP_PROXY and HTTPS_PROXY, and send text
// somewhere nobody consented to), and a redirect is handed back, not followed.
func newClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type ltLanguage struct {
	Code    string   `json:"code"`
	Targets []string `json:"targets"`
}

type ltDetection struct {
	Language   string  `json:"language"`
	Confidence float64 `json:"confidence"`
}

type ltTranslateRequest struct {
	Q      []string `json:"q"`
	Source string   `json:"source"`
	Target string   `json:"target"`
	Format string   `json:"format"`
	APIKey string   `json:"api_key,omitempty"`
}

type ltDetectRequest struct {
	Q      string `json:"q"`
	APIKey string `json:"api_key,omitempty"`
}

type ltTranslateAnswer struct {
	TranslatedText []string `json:"translatedText"`
}

// Languages implements Provider.
func (p *LibreTranslate) Languages(ctx context.Context) (map[string][]string, error) {
	var langs []ltLanguage
	if err := p.call(ctx, http.MethodGet, "languages", nil, &langs); err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(langs))
	for _, l := range langs {
		if !schema.ValidLanguageTag(l.Code) {
			continue
		}
		var targets []string
		for _, t := range l.Targets {
			if t != l.Code && schema.ValidLanguageTag(t) {
				targets = append(targets, t)
			}
		}
		out[l.Code] = targets
	}
	return out, nil
}

// Detect implements Provider.
func (p *LibreTranslate) Detect(ctx context.Context, text string) (Detection, error) {
	var answer []ltDetection
	if err := p.call(ctx, http.MethodPost, "detect", ltDetectRequest{Q: text, APIKey: p.apiKey}, &answer); err != nil {
		return Detection{}, err
	}
	if len(answer) == 0 {
		return Detection{}, &Error{Reason: schema.TranslationReasonProviderError, Err: errors.New("detect answered no language")}
	}
	conf := int(answer[0].Confidence + 0.5)
	return Detection{Lang: answer[0].Language, Confidence: min(max(conf, 0), 100)}, nil
}

// Translate implements Provider.
func (p *LibreTranslate) Translate(ctx context.Context, segments []string, source, target string) ([]string, error) {
	if source == "" || source == "auto" {
		// Never: see the type's comment.
		return nil, &Error{Reason: schema.TranslationReasonProviderError, Err: errors.New("translate needs an explicit source")}
	}
	var answer ltTranslateAnswer
	req := ltTranslateRequest{Q: segments, Source: source, Target: target, Format: "text", APIKey: p.apiKey}
	if err := p.call(ctx, http.MethodPost, "translate", req, &answer); err != nil {
		return nil, err
	}
	if len(answer.TranslatedText) != len(segments) {
		return nil, &Error{Reason: schema.TranslationReasonProviderError,
			Err: fmt.Errorf("translate answered %d segments for %d", len(answer.TranslatedText), len(segments))}
	}
	return answer.TranslatedText, nil
}

// call sends one request to path under the endpoint and decodes a 200 answer
// into out. Any other status is a failure with its reason; the answer's body
// is not quoted in the error, since it may echo the request's text.
func (p *LibreTranslate) call(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return &Error{Reason: schema.TranslationReasonProviderError, Err: err}
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base.JoinPath(path).String(), reader)
	if err != nil {
		return &Error{Reason: schema.TranslationReasonProviderError, Err: err}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return &Error{Reason: classify(err), Err: errors.New(redact(err))}
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return &Error{Reason: schema.TranslationReasonProviderRedirect, Err: fmt.Errorf("%s answered %d; redirects are not followed", path, resp.StatusCode)}
	case resp.StatusCode != http.StatusOK:
		return &Error{Reason: schema.TranslationReasonProviderError, Err: fmt.Errorf("%s answered %d", path, resp.StatusCode)}
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxProviderAnswerBytes))
	if err := dec.Decode(out); err != nil {
		return &Error{Reason: classify(err), Err: fmt.Errorf("%s: undecodable answer", path)}
	}
	return nil
}

// classify is the reason of a transport error: a timeout, or any other
// provider error.
func classify(err error) schema.TranslationReason {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return schema.TranslationReasonProviderTimeout
	}
	return schema.TranslationReasonProviderError
}

// redact is a transport error's text without the URL, which is the
// operator's endpoint and is not secret, but keeps the error stable for logs.
func redact(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	return err.Error()
}
