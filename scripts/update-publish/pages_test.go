package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fakeAccount    = "0123456789abcdef0123456789abcdef"
	deploySentinel = "TEST_DEPLOY_CREDENTIAL_SENTINEL"
	uploadSentinel = "TEST_UPLOAD_CREDENTIAL_SENTINEL"
	previousID     = "11111111-1111-4111-8111-111111111111"
	newID          = "22222222-2222-4222-8222-222222222222"
)

const fakeProjectPath = "/client/v4/accounts/" + fakeAccount + "/pages/projects/conch-updates"

type fakePages struct {
	t         *testing.T
	client    *pagesClient
	url       string
	mode      string
	bundle    map[string][]byte
	mu        sync.Mutex
	calls     []string
	checked   []string
	assets    map[string][]byte
	live      map[string][]byte
	pending   map[string][]byte
	before    []string
	confirmed []string
	deployed  bool
}

func newFakePages(t *testing.T, fixture *fixture, mode string) *fakePages {
	t.Helper()
	f := &fakePages{
		t: t, mode: mode, bundle: maps.Clone(fixture.bundle), live: maps.Clone(fixture.live),
		assets: make(map[string][]byte),
	}
	if mode == "cached" {
		for name, data := range f.bundle {
			sum := sha256.Sum256(append([]byte(path.Ext(name)+"\x00"), data...))
			f.assets[hex.EncodeToString(sum[:16])] = data
		}
	}
	server := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 5 * time.Second
	f.client = newPages(client, server.URL+"/client/v4", fakeAccount, deploySentinel)
	f.url = server.URL
	return f
}

func (f *fakePages) apiCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakePages) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.TLS == nil {
		f.reject(w, "request did not use TLS")
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/client/v4/") {
		f.serveHost(w, r)
		return
	}
	expected := deploySentinel
	if strings.HasPrefix(r.URL.Path, "/client/v4/pages/assets/") {
		expected = uploadSentinel
	}
	if r.Header.Get("Authorization") != "Bearer "+expected || strings.Contains(r.RequestURI, expected) {
		f.reject(w, "Pages request used unexpected credential placement")
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET " + fakeProjectPath:
		f.project(w)
	case "GET " + fakeProjectPath + "/upload-token":
		f.calls = append(f.calls, "upload-token")
		if len(f.before) != 2*len(feedPaths()) {
			f.reject(w, "asset staging started before live preflight finished")
			return
		}
		fakeResult(w, map[string]string{"jwt": uploadSentinel})
	case "POST /client/v4/pages/assets/check-missing":
		f.checkMissing(w, r)
	case "POST /client/v4/pages/assets/upload":
		f.upload(w, r)
	case "POST /client/v4/pages/assets/upsert-hashes":
		f.upsert(w, r)
	case "POST " + fakeProjectPath + "/deployments":
		f.create(w, r)
	case "GET " + fakeProjectPath + "/deployments/" + newID:
		f.calls = append(f.calls, "status")
		f.activate()
		fakeResult(w, testDeployment(newID, "success"))
	default:
		f.reject(w, "unexpected Pages API endpoint")
	}
}

func (f *fakePages) serveHost(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" ||
		r.Header.Get("Cache-Control") != "no-cache" || r.URL.RawQuery != "" {
		f.reject(w, "unexpected update host request")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if f.mode == "host redirect" {
		w.Header().Set("Location", "/redirect-target/"+deploySentinel)
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	if f.deployed {
		f.confirmed = append(f.confirmed, name)
	} else {
		f.before = append(f.before, name)
	}
	data, ok := f.live[name]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if f.mode != "missing headers" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
	if f.deployed && f.mode == "stale bytes" && name == windowsFeed {
		data = []byte(deploySentinel)
	}
	_, _ = w.Write(data)
}

func (f *fakePages) project(w http.ResponseWriter) {
	f.calls = append(f.calls, "project")
	var prior any = testDeployment(previousID, "success")
	switch {
	case f.mode == "first" || f.mode == "live feeds without canonical deployment":
		prior = nil
	case f.mode == "changed production" && len(f.calls) > 1:
		prior = testDeployment(newID, "success")
	}
	fakeResult(w, map[string]any{
		"canonical_deployment": prior,
		"latest_deployment":    map[string]string{"environment": "preview", "id": "33333333-3333-4333-8333-333333333333"},
		"production_branch":    "release",
	})
}

func (f *fakePages) checkMissing(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, "check-missing")
	var input struct{ Hashes []string }
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Hashes) != len(f.bundle) {
		f.reject(w, "check-missing did not supply every asset hash")
		return
	}
	f.checked = input.Hashes
	missing := make([]string, 0, len(input.Hashes))
	for _, hash := range input.Hashes {
		raw, err := hex.DecodeString(hash)
		if err != nil || len(raw) != 16 || strings.ToLower(hash) != hash {
			f.reject(w, "invalid asset hash")
			return
		}
		if _, hit := f.assets[hash]; !hit {
			missing = append(missing, hash)
		}
	}
	fakeResult(w, missing)
}

func (f *fakePages) upload(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, "upload")
	switch f.mode {
	case "API error":
		http.Error(w, r.Header.Get("Authorization")+" "+deploySentinel, http.StatusBadRequest)
		return
	case "API error envelope":
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]string{{"message": deploySentinel + " " + uploadSentinel}}})
		return
	case "API redirect":
		w.Header().Set("Location", "/redirect-target/"+deploySentinel)
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	var items []struct {
		Key, Value string
		Base64     bool
		Metadata   map[string]string
	}
	if err := json.NewDecoder(r.Body).Decode(&items); err != nil || len(items) != len(f.checked) {
		f.reject(w, "upload did not supply all missing assets")
		return
	}
	for _, item := range items {
		data, err := base64.StdEncoding.DecodeString(item.Value)
		if err != nil || !item.Base64 || item.Metadata["contentType"] != "application/json" || !slices.Contains(f.checked, item.Key) {
			f.reject(w, "invalid asset payload")
			return
		}
		f.assets[item.Key] = data
	}
	count := len(items)
	var failed []string
	if f.mode == "partial upload" {
		count--
		failed = []string{items[0].Key}
	}
	fakeResult(w, map[string]any{"successful_key_count": count, "unsuccessful_keys": failed})
}

func (f *fakePages) upsert(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, "upsert-hashes")
	var input struct{ Hashes []string }
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || !slices.Equal(input.Hashes, f.checked) {
		f.reject(w, "upsert did not register all checked hashes")
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
}

func (f *fakePages) create(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, "create")
	if len(f.before) != 2*len(feedPaths()) || f.deployed {
		f.reject(w, "creation did not follow complete live preflight or was repeated")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil { // #nosec G120 -- the loopback fixture bounds r.Body with MaxBytesReader above.
		f.reject(w, "could not parse deployment form")
		return
	}
	form := r.MultipartForm
	defer func() { _ = form.RemoveAll() }()
	if !slices.Equal(form.Value["branch"], []string{"release"}) || len(form.Value["manifest"]) != 1 ||
		len(form.Value) != 2 || len(form.File) != 1 || len(form.File["_headers"]) != 1 || form.File["_headers"][0].Filename != "_headers" {
		f.reject(w, "invalid deployment form fields")
		return
	}
	var manifest map[string]string
	if err := json.Unmarshal([]byte(form.Value["manifest"][0]), &manifest); err != nil || len(manifest) != len(f.bundle) {
		f.reject(w, "invalid deployment manifest")
		return
	}
	file, err := form.File["_headers"][0].Open()
	if err != nil {
		f.reject(w, "could not read _headers")
		return
	}
	defer func() { _ = file.Close() }()
	headerBytes, err := io.ReadAll(file)
	if err != nil || !strings.Contains(string(headerBytes), "/*\n  X-Content-Type-Options: nosniff\n") {
		f.reject(w, "missing nosniff in _headers")
		return
	}
	staged := make(map[string][]byte)
	for route, hash := range manifest {
		name, absolute := strings.CutPrefix(route, "/")
		want, exists := f.bundle[name]
		got, uploaded := f.assets[hash]
		if !absolute || !exists || !uploaded || !bytes.Equal(got, want) ||
			!strings.Contains(string(headerBytes), fmt.Sprintf("/%s\n  Content-Type: application/json\n", name)) {
			f.reject(w, "deployment references unexpected asset bytes, path or headers")
			return
		}
		staged[name] = got
	}
	f.pending = staged
	switch f.mode {
	case "async":
		fakeResult(w, testDeployment(newID, "active"))
	case "failed deployment":
		fakeResult(w, testDeployment(newID, "failure"))
	case "invalid create response":
		f.activate()
		_, _ = io.WriteString(w, "invalid JSON")
	default:
		f.activate()
		fakeResult(w, testDeployment(newID, "success"))
	}
}

func (f *fakePages) activate() {
	// The fake switches the entire manifest in a single assignment.
	f.live = f.pending
	f.deployed = true
}

func (f *fakePages) reject(w http.ResponseWriter, msg string) {
	f.t.Error(msg)
	http.Error(w, "fixture rejected request", http.StatusBadRequest)
}

func testDeployment(id, status string) map[string]any {
	return map[string]any{
		"id": id, "environment": "production",
		"latest_stage": map[string]string{"name": "deploy", "status": status},
	}
}

func fakeResult(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
}
