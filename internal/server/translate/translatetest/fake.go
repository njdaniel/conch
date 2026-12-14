// Package translatetest is a fake LibreTranslate provider for tests
// (docs/design/chat-translation.md §8): an httptest server speaking the
// LibreTranslate API, deterministic (it tags each segment with its target),
// with switches for detection, latency, errors, redirects and placeholder
// mangling, and a record of every call it was sent.
//
// Input: switches set by a test. Output: HTTP answers and the calls it saw.
// It owns nothing of conchd; only tests import it.
package translatetest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
)

// Call is one request the fake received.
type Call struct {
	Path   string
	Q      []string
	Source string
	Target string
	APIKey string
}

// Fake is the fake provider. Its zero switches answer every call at once:
// detection "es" at 95, every pair of DefaultLanguages, and translations
// "[target] text" with every placeholder kept.
type Fake struct {
	*httptest.Server

	mu sync.Mutex
	// Detect decides a detection from the text; nil detects Lang at
	// Confidence.
	Detect     func(text string) (string, int)
	Lang       string
	Confidence int
	// Languages is the pairs listed; nil means DefaultLanguages.
	Languages map[string][]string
	// Status, when set, is the status of every answer (a 500, say).
	Status int
	// RedirectTo, when set, answers every call with a 302 to it.
	RedirectTo string
	// Mangle drops every placeholder from translations.
	Mangle bool
	// Gate, when set, holds every detect and translate call until it is
	// closed or receives: a provider that takes as long as the test says.
	Gate chan struct{}
	// Entered, when set, is told of every detect and translate call before
	// it waits at Gate.
	Entered chan string

	calls []Call
}

// DefaultLanguages is the fake's language list.
var DefaultLanguages = map[string][]string{
	"en":      {"es", "de", "fr", "ru", "ja", "ar", "zh-Hans"},
	"es":      {"en", "de", "fr"},
	"de":      {"en", "es"},
	"fr":      {"en", "es"},
	"ru":      {"en"},
	"ja":      {"en"},
	"ar":      {"en"},
	"zh-Hans": {"en"},
}

var placeholder = regexp.MustCompile(`⟦[0-9]+⟧`)

// New starts a fake provider; it is closed when the test ends through the
// returned value's Close.
func New() *Fake {
	f := &Fake{Lang: "es", Confidence: 95}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Set changes switches under the fake's lock.
func (f *Fake) Set(change func(f *Fake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// Calls returns the calls received so far whose path is path ("" for all).
func (f *Fake) Calls(path string) []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Call
	for _, c := range f.calls {
		if path == "" || c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

// Count is len(Calls(path)).
func (f *Fake) Count(path string) int { return len(f.Calls(path)) }

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	path = path[strings.LastIndex(path, "/")+1:]
	var body struct {
		Q      json.RawMessage `json:"q"`
		Source string          `json:"source"`
		Target string          `json:"target"`
		APIKey string          `json:"api_key"`
	}
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	call := Call{Path: path, Source: body.Source, Target: body.Target, APIKey: body.APIKey}
	var one string
	if json.Unmarshal(body.Q, &call.Q) != nil && json.Unmarshal(body.Q, &one) == nil {
		call.Q = []string{one}
	}

	f.mu.Lock()
	f.calls = append(f.calls, call)
	status, redirect, gate, entered := f.Status, f.RedirectTo, f.Gate, f.Entered
	f.mu.Unlock()

	if path != "languages" {
		if entered != nil {
			entered <- path
		}
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
	}
	if redirect != "" {
		http.Redirect(w, r, redirect, http.StatusFound)
		return
	}
	if status != 0 && status != http.StatusOK {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"fake failure"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch path {
	case "languages":
		langs := f.Languages
		if langs == nil {
			langs = DefaultLanguages
		}
		type lang struct {
			Code    string   `json:"code"`
			Name    string   `json:"name"`
			Targets []string `json:"targets"`
		}
		var out []lang
		for code, targets := range langs {
			out = append(out, lang{Code: code, Name: code, Targets: targets})
		}
		_ = json.NewEncoder(w).Encode(out)
	case "detect":
		text := strings.Join(call.Q, "\n")
		lang, conf := f.Lang, f.Confidence
		if f.Detect != nil {
			lang, conf = f.Detect(text)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"language": lang, "confidence": conf}})
	case "translate":
		if call.Source == "auto" || call.Source == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"the fake refuses auto"}`))
			return
		}
		out := make([]string, len(call.Q))
		for i, q := range call.Q {
			if f.Mangle {
				q = placeholder.ReplaceAllString(q, "")
			}
			out[i] = "[" + call.Target + "] " + q
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"translatedText": out})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}
