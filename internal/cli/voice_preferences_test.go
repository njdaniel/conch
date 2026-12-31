package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// voice mute, unmute and mutes (issue #2630) against a fake of the two
// routes, GET and PUT /v1/voice/preferences.

func volumes(v ...schema.VoiceVolumeV1) schema.VoicePreferencesV1 {
	if v == nil {
		v = []schema.VoiceVolumeV1{}
	}
	return schema.VoicePreferencesV1{Volumes: v}
}

// voicePrefsFake serves one person's voice preferences as conchd does: GET
// answers the document, PUT decodes it strictly, validates it, stores it
// normalised (full volume not kept, ascending ids) and answers what it
// stored. A refusal set for a method is answered instead.
type voicePrefsFake struct {
	*httptest.Server

	mu       sync.Mutex
	doc      schema.VoicePreferencesV1
	requests []string
	auth     []string
	puts     []schema.VoicePreferencesV1
	// refuse is the status and error document for a method ("GET", "PUT").
	refuse map[string]voicePrefsRefusal
	// rawGet, when set, is the body GET answers with, whatever doc holds.
	rawGet string
}

type voicePrefsRefusal struct {
	status     int
	body       schema.Error
	retryAfter string
}

func newVoicePrefsFake(t *testing.T, doc schema.VoicePreferencesV1) *voicePrefsFake {
	t.Helper()
	f := &voicePrefsFake{doc: doc, refuse: map[string]voicePrefsRefusal{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		if r.URL.Path != "/v1/voice/preferences" || (r.Method != http.MethodGet && r.Method != http.MethodPut) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if refusal, ok := f.refuse[r.Method]; ok {
			if refusal.retryAfter != "" {
				w.Header().Set("Retry-After", refusal.retryAfter)
			}
			w.WriteHeader(refusal.status)
			_ = json.NewEncoder(w).Encode(refusal.body)
			return
		}
		if r.Method == http.MethodGet {
			if f.rawGet != "" {
				_, _ = w.Write([]byte(f.rawGet))
				return
			}
			_ = json.NewEncoder(w).Encode(f.doc)
			return
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		var put schema.VoicePreferencesV1
		if err := dec.Decode(&put); err != nil || put.Validate() != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(schema.Error{Code: "invalid_request", Message: "refused by the fake"})
			return
		}
		f.puts = append(f.puts, put)
		stored := []schema.VoiceVolumeV1{}
		for _, v := range put.Volumes {
			if v.VolumePercent == schema.MaxVoiceVolumePercent {
				continue
			}
			if v.UnmutePercent == schema.MaxVoiceVolumePercent {
				v.UnmutePercent = 0
			}
			stored = append(stored, v)
		}
		sort.Slice(stored, func(i, j int) bool { return stored[i].PrincipalID < stored[j].PrincipalID })
		f.doc = schema.VoicePreferencesV1{Volumes: stored}
		_ = json.NewEncoder(w).Encode(f.doc)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *voicePrefsFake) seen() (requests []string, puts []schema.VoicePreferencesV1, doc schema.VoicePreferencesV1) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.requests...), append([]schema.VoicePreferencesV1{}, f.puts...), f.doc
}

const (
	voicePrefsGet = "GET /v1/voice/preferences"
	voicePrefsPut = "PUT /v1/voice/preferences"
)

func TestVoiceMuteAndUnmute(t *testing.T) {
	tests := []struct {
		name    string
		verb    string
		start   schema.VoicePreferencesV1
		wantOut string
		// wantPut is the document the command sends; nil when it must send
		// none.
		wantPut *schema.VoicePreferencesV1
		// wantDoc is what the server holds afterwards.
		wantDoc schema.VoicePreferencesV1
	}{
		{
			name: "mute someone new", verb: "mute", start: volumes(),
			wantOut: "saved voice mute for principal 7. Playback changes once your client supports voice preferences.\n",
			wantPut: ptr(volumes(schema.VoiceVolumeV1{PrincipalID: 7})),
			wantDoc: volumes(schema.VoiceVolumeV1{PrincipalID: 7}),
		},
		{
			name: "mute keeps every other entry as it was read", verb: "mute",
			start:   volumes(schema.VoiceVolumeV1{PrincipalID: 3}, schema.VoiceVolumeV1{PrincipalID: 9, UnmutePercent: 60}, schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35}),
			wantOut: "saved voice mute for principal 7. Playback changes once your client supports voice preferences.\n",
			wantPut: ptr(volumes(schema.VoiceVolumeV1{PrincipalID: 3}, schema.VoiceVolumeV1{PrincipalID: 9, UnmutePercent: 60}, schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35}, schema.VoiceVolumeV1{PrincipalID: 7})),
			wantDoc: volumes(schema.VoiceVolumeV1{PrincipalID: 3}, schema.VoiceVolumeV1{PrincipalID: 7}, schema.VoiceVolumeV1{PrincipalID: 9, UnmutePercent: 60}, schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35}),
		},
		{
			name: "mute remembers a volume that was turned down", verb: "mute",
			start:   volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 40}),
			wantOut: "saved voice mute for principal 7. Playback changes once your client supports voice preferences.\n",
			wantPut: ptr(volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 40})),
			wantDoc: volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 40}),
		},
		{
			name: "mute of someone already muted writes nothing", verb: "mute",
			start:   volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 40}),
			wantOut: "principal 7 was already muted for you in voice\n",
			wantDoc: volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 40}),
		},
		{
			name: "unmute returns to the volume the mute remembers", verb: "unmute",
			start:   volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 40}, schema.VoiceVolumeV1{PrincipalID: 12}),
			wantOut: "saved voice unmute for principal 7 at 40% volume. Playback changes once your client supports voice preferences.\n",
			wantPut: ptr(volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 40}, schema.VoiceVolumeV1{PrincipalID: 12})),
			wantDoc: volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 40}, schema.VoiceVolumeV1{PrincipalID: 12}),
		},
		{
			name: "unmute to full volume drops the entry", verb: "unmute",
			start:   volumes(schema.VoiceVolumeV1{PrincipalID: 7}, schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35}),
			wantOut: "saved voice unmute for principal 7 at full volume. Playback changes once your client supports voice preferences.\n",
			wantPut: ptr(volumes(schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35})),
			wantDoc: volumes(schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35}),
		},
		{
			name: "unmute of the last mute sends an empty list, not null", verb: "unmute",
			start:   volumes(schema.VoiceVolumeV1{PrincipalID: 7}),
			wantOut: "saved voice unmute for principal 7 at full volume. Playback changes once your client supports voice preferences.\n",
			wantPut: ptr(volumes()),
			wantDoc: volumes(),
		},
		{
			name: "unmute leaves a turned-down volume alone", verb: "unmute",
			start:   volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 40}),
			wantOut: "principal 7 is not muted for you in voice\n",
			wantDoc: volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 40}),
		},
		{
			name: "unmute of someone with no entry writes nothing", verb: "unmute",
			start:   volumes(schema.VoiceVolumeV1{PrincipalID: 12}),
			wantOut: "principal 7 is not muted for you in voice\n",
			wantDoc: volumes(schema.VoiceVolumeV1{PrincipalID: 12}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			fake := newVoicePrefsFake(t, tt.start)
			stdout, stderr, err := runCLI(t, "", "voice", tt.verb, "--server", fake.URL, "7")
			if err != nil {
				t.Fatalf("err = %v, want exit 0", err)
			}
			if stdout != tt.wantOut {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantOut)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want none", stderr)
			}
			requests, puts, doc := fake.seen()
			wantRequests := []string{voicePrefsGet}
			if tt.wantPut != nil {
				wantRequests = append(wantRequests, voicePrefsPut)
			}
			if !reflect.DeepEqual(requests, wantRequests) {
				t.Errorf("requests = %v, want %v", requests, wantRequests)
			}
			switch {
			case tt.wantPut == nil && len(puts) != 0:
				t.Errorf("sent %+v, want no write", puts)
			case tt.wantPut != nil && (len(puts) != 1 || !reflect.DeepEqual(puts[0], *tt.wantPut)):
				t.Errorf("sent %+v, want %+v", puts, *tt.wantPut)
			}
			if !reflect.DeepEqual(doc, tt.wantDoc) {
				t.Errorf("the server holds %+v, want %+v", doc, tt.wantDoc)
			}
			for i, a := range fake.auth {
				if a != "Bearer "+fakeToken {
					t.Errorf("request %d carried Authorization %q", i+1, a)
				}
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestVoicePreferencesConditionalWrite(t *testing.T) {
	muted := schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 40}
	quiet := schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 40}
	other := schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35}
	tag := func(revision int) string { return fmt.Sprintf(`"%064x"`, revision) }
	tests := []struct {
		name          string
		verb          string
		start         schema.VoicePreferencesV1
		fresh         *schema.VoicePreferencesV1
		stale         bool
		noTag         bool
		wantTags      []string
		wantFinalRead bool
		want          schema.VoicePreferencesV1
		wantErr       string
	}{
		{
			name: "mute keeps the new volumes", verb: "mute", start: volumes(),
			fresh: ptr(volumes(quiet, other)), wantTags: []string{tag(1), tag(2)},
			want: volumes(muted, other),
		},
		{
			name: "unmute uses the new remembered volume", verb: "unmute", start: volumes(schema.VoiceVolumeV1{PrincipalID: 7}),
			fresh: ptr(volumes(muted, other)), wantTags: []string{tag(1), tag(2)},
			want: volumes(quiet, other),
		},
		{
			name: "another device already made the change", verb: "mute", start: volumes(),
			fresh: ptr(volumes(muted, other)), wantTags: []string{tag(1)}, wantFinalRead: true,
			want: volumes(muted, other),
		},
		{
			name: "all three attempts are stale", verb: "mute", start: volumes(other), stale: true,
			wantTags: []string{tag(1), tag(2), tag(3)}, want: volumes(schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 38}),
			wantErr: "your voice preferences kept changing. Run the command again",
		},
		{
			name: "older server sends no tag", verb: "mute", start: volumes(quiet, other), noTag: true,
			wantTags: []string{""}, want: volumes(muted, other),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			var mu sync.Mutex
			var requests, conditions []string
			doc, revision := tt.start, 1
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, r.Method+" "+r.URL.Path)
				if r.Method == http.MethodPut {
					condition := r.Header.Get("If-Match")
					if condition == "" && len(r.Header.Values("If-Match")) != 0 {
						t.Error("sent an empty If-Match header")
					}
					conditions = append(conditions, condition)
					if len(conditions) == 1 && tt.fresh != nil {
						doc = *tt.fresh
						revision++
					}
					if tt.stale {
						changed := other
						changed.VolumePercent += len(conditions)
						doc = volumes(changed)
						revision++
					}
					if condition != "" && condition != tag(revision) {
						w.WriteHeader(http.StatusPreconditionFailed)
						if tt.verb != "unmute" {
							_ = json.NewEncoder(w).Encode(schema.Error{Code: "conflict", Message: "stale tag " + condition})
						}
						return
					}
					var put schema.VoicePreferencesV1
					if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
						t.Errorf("decode write: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					doc = put
					revision++
				}
				if !tt.noTag {
					w.Header().Set("ETag", tag(revision))
				}
				_ = json.NewEncoder(w).Encode(doc)
			}))
			t.Cleanup(server.Close)
			stdout, stderr, err := runCLI(t, "", "voice", tt.verb, "7", "--json", "--server", server.URL)
			if tt.wantErr != "" {
				if err == nil || ErrorLine(err) != tt.wantErr || stdout != "" {
					t.Errorf("stdout = %q, error = %v; want no output and %q", stdout, err, tt.wantErr)
				}
			} else {
				wantJSON, marshalErr := json.Marshal(tt.want)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				if err != nil || stdout != string(wantJSON)+"\n" {
					t.Errorf("stdout = %q, error = %v; want %s and success", stdout, err, wantJSON)
				}
			}
			if stderr != "" {
				t.Errorf("stderr = %q; want empty before main prints any error", stderr)
			}
			wantRequests := []string{}
			for range tt.wantTags {
				wantRequests = append(wantRequests, voicePrefsGet, voicePrefsPut)
			}
			if tt.wantFinalRead {
				wantRequests = append(wantRequests, voicePrefsGet)
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(requests, wantRequests) {
				t.Errorf("requests = %v, want %v", requests, wantRequests)
			}
			if !reflect.DeepEqual(conditions, tt.wantTags) {
				t.Errorf("If-Match headers = %q, want %q", conditions, tt.wantTags)
			}
			if !reflect.DeepEqual(doc, tt.want) {
				t.Errorf("saved = %+v, want %+v", doc, tt.want)
			}
		})
	}
}

func TestVoiceMutes(t *testing.T) {
	tests := []struct {
		name    string
		doc     schema.VoicePreferencesV1
		wantOut string
	}{
		{"nothing set", volumes(), "you have not muted anyone in voice\n"},
		{"only volumes turned down", volumes(schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35}), "you have not muted anyone in voice\n"},
		{
			"mutes in id order, a turned-down volume left out",
			volumes(schema.VoiceVolumeV1{PrincipalID: 3}, schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 60}, schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35}),
			"3 muted unmute_percent=100\n7 muted unmute_percent=60\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			fake := newVoicePrefsFake(t, tt.doc)
			stdout, stderr, err := runCLI(t, "", "voice", "mutes", "--server", fake.URL)
			if err != nil {
				t.Fatalf("err = %v, want exit 0", err)
			}
			if stdout != tt.wantOut || stderr != "" {
				t.Errorf("stdout = %q, stderr = %q; want %q and none", stdout, stderr, tt.wantOut)
			}
			if requests, puts, _ := fake.seen(); !reflect.DeepEqual(requests, []string{voicePrefsGet}) || len(puts) != 0 {
				t.Errorf("requests = %v, writes = %d; want one read", requests, len(puts))
			}
		})
	}
}

// --json prints the document as the server now holds it, decodable into the
// schema type, whichever command and whether or not it wrote.
func TestVoiceMuteCommandsJSON(t *testing.T) {
	start := volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 60}, schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35})
	tests := []struct {
		name string
		args []string
		want schema.VoicePreferencesV1
	}{
		{"mutes", []string{"voice", "mutes", "--json"}, start},
		{"mutes of nothing", []string{"voice", "mutes", "--json"}, volumes()},
		{"mute, flag after the id", []string{"voice", "mute", "12", "--json"}, volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 60}, schema.VoiceVolumeV1{PrincipalID: 12, UnmutePercent: 35})},
		{"mute that changes nothing", []string{"voice", "mute", "--json", "7"}, start},
		{"unmute", []string{"voice", "unmute", "--json", "7"}, volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 60}, schema.VoiceVolumeV1{PrincipalID: 12, VolumePercent: 35})},
		{"unmute that changes nothing", []string{"voice", "unmute", "--json", "12"}, start},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			doc := start
			if tt.name == "mutes of nothing" {
				doc = volumes()
			}
			fake := newVoicePrefsFake(t, doc)
			stdout, stderr, err := runCLI(t, "", append(tt.args, "--server", fake.URL)...)
			if err != nil {
				t.Fatalf("err = %v, want exit 0", err)
			}
			if stderr != "" {
				t.Errorf("stderr = %q", stderr)
			}
			dec := json.NewDecoder(strings.NewReader(stdout))
			dec.DisallowUnknownFields()
			var got schema.VoicePreferencesV1
			if err := dec.Decode(&got); err != nil {
				t.Fatalf("stdout is not a voice preferences document: %v: %q", err, stdout)
			}
			if err := got.Validate(); err != nil {
				t.Errorf("document invalid: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("document = %+v, want %+v", got, tt.want)
			}
			want, err := json.Marshal(tt.want)
			if err != nil {
				t.Fatal(err)
			}
			if stdout != string(want)+"\n" {
				t.Errorf("stdout = %q, want %q", stdout, string(want)+"\n")
			}
		})
	}
}

// A refusal is one clean line in the command's own words, chosen by the
// server's code; what the server wrote never reaches the output.
func TestVoiceMuteCommandsRefusals(t *testing.T) {
	const hostileMessage = "no\n\x1b[2Jfake line"
	refusal := func(status int, code string) voicePrefsRefusal {
		return voicePrefsRefusal{status: status, body: schema.Error{Code: code, Message: hostileMessage}}
	}
	tests := []struct {
		name    string
		args    []string
		method  string // which request is refused
		refusal voicePrefsRefusal
		wantErr string
		// wantWrite is whether the command still sent a write.
		wantWrite bool
	}{
		{"mutes as an agent", []string{"voice", "mutes"}, "GET", refusal(http.StatusForbidden, "forbidden"), "only a person may do this: agents do not use voice", false},
		{"mute as an agent", []string{"voice", "mute", "7"}, "GET", refusal(http.StatusForbidden, "forbidden"), "only a person may do this: agents do not use voice", false},
		{"unmute as an agent", []string{"voice", "unmute", "7"}, "GET", refusal(http.StatusForbidden, "forbidden"), "only a person may do this: agents do not use voice", false},
		{"mutes as a guest", []string{"voice", "mutes"}, "GET", refusal(http.StatusForbidden, schema.ErrorCodeGuestNotAllowed), "a guest may not do this", false},
		{"mute with authentication off", []string{"voice", "mute", "7"}, "GET", refusal(http.StatusBadRequest, schema.ErrorCodeVoiceRequiresAuth), "authentication off", false},
		{"mutes not signed in", []string{"voice", "mutes"}, "GET", refusal(http.StatusUnauthorized, "unauthenticated"), "not logged in", false},
		{"mute yourself", []string{"voice", "mute", "7"}, "PUT", refusal(http.StatusBadRequest, "invalid_request"), "you cannot mute yourself", true},
		{"unmute refused at the write", []string{"voice", "unmute", "9"}, "PUT", refusal(http.StatusInternalServerError, "internal_error"), "the server failed; nothing was changed", true},
		{
			"mute too often", []string{"voice", "mute", "7"}, "PUT",
			voicePrefsRefusal{status: http.StatusTooManyRequests, retryAfter: "30", body: schema.Error{Code: schema.ErrorCodeRateLimited, Message: hostileMessage, RetryAfterSeconds: 30}},
			"too many tries: wait", true,
		},
		{"a code this client does not know", []string{"voice", "mutes"}, "GET", refusal(http.StatusTeapot, "pwned\x1b[31m"), "the server refused this (HTTP 418)", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			start := volumes(schema.VoiceVolumeV1{PrincipalID: 9})
			fake := newVoicePrefsFake(t, start)
			fake.refuse[tt.method] = tt.refusal
			stdout, stderr, err := runCLI(t, "", append(tt.args, "--server", fake.URL)...)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			line := ErrorLine(err)
			if strings.ContainsAny(line, "\n\x1b") || strings.Contains(line, "fake line") || strings.Contains(line, "pwned") {
				t.Errorf("the server's words reached the error line: %q", line)
			}
			if stdout != "" || stderr != "" {
				t.Errorf("stdout = %q, stderr = %q; want nothing printed on a refusal", stdout, stderr)
			}
			requests, _, doc := fake.seen()
			wrote := false
			for _, r := range requests {
				wrote = wrote || r == voicePrefsPut
			}
			if wrote != tt.wantWrite {
				t.Errorf("write sent = %t, want %t (requests %v)", wrote, tt.wantWrite, requests)
			}
			if !reflect.DeepEqual(doc, start) {
				t.Errorf("the server's document changed to %+v", doc)
			}
		})
	}
}

// A document the server sends that is not a valid one is neither printed nor
// sent back, and a full document is not grown past its limit.
func TestVoiceMuteCommandsBadDocuments(t *testing.T) {
	full := make([]schema.VoiceVolumeV1, schema.MaxVoiceVolumes)
	for i := range full {
		full[i] = schema.VoiceVolumeV1{PrincipalID: int64(1000 + i)}
	}
	fullBody, err := json.Marshal(schema.VoicePreferencesV1{Volumes: full})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		args    []string
		rawGet  string
		wantErr string
	}{
		{"volume out of range", []string{"voice", "mutes"}, `{"volumes":[{"principal_id":7,"volume_percent":150}]}`, "invalid voice preferences"},
		{"volumes missing", []string{"voice", "mute", "7"}, `{}`, "invalid voice preferences"},
		{"volumes null", []string{"voice", "unmute", "7"}, `{"volumes":null}`, "invalid voice preferences"},
		{"a participant twice", []string{"voice", "mute", "7"}, `{"volumes":[{"principal_id":9,"volume_percent":0},{"principal_id":9,"volume_percent":10}]}`, "invalid voice preferences"},
		{"not JSON", []string{"voice", "mutes"}, `<html>proxy says no</html>`, "decode voice preferences response"},
		{"mute one more than a full document holds", []string{"voice", "mute", "7"}, string(fullBody), "the most they hold"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			fake := newVoicePrefsFake(t, volumes())
			fake.rawGet = tt.rawGet
			stdout, _, err := runCLI(t, "", append(tt.args, "--server", fake.URL)...)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if strings.ContainsAny(ErrorLine(err), "\n\x1b") {
				t.Errorf("error is not one clean line: %q", ErrorLine(err))
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing", stdout)
			}
			if requests, puts, _ := fake.seen(); len(puts) != 0 || !reflect.DeepEqual(requests, []string{voicePrefsGet}) {
				t.Errorf("requests = %v, want the read alone", requests)
			}
		})
	}
	t.Run("a full document still mutes one it already names", func(t *testing.T) {
		isolateConfig(t)
		turnedDown := append([]schema.VoiceVolumeV1{}, full...)
		turnedDown[0].VolumePercent = 50
		fake := newVoicePrefsFake(t, schema.VoicePreferencesV1{Volumes: turnedDown})
		if _, _, err := runCLI(t, "", "voice", "mute", "--server", fake.URL, "1000"); err != nil {
			t.Fatalf("err = %v, want exit 0", err)
		}
		_, puts, doc := fake.seen()
		if len(puts) != 1 || len(doc.Volumes) != schema.MaxVoiceVolumes || doc.Volumes[0] != (schema.VoiceVolumeV1{PrincipalID: 1000, UnmutePercent: 50}) {
			t.Errorf("writes = %d, first entry = %+v", len(puts), doc.Volumes[0])
		}
	})
}

func TestVoiceMuteCommandsUsageErrors(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"mute with no id", []string{"voice", "mute"}, "voice mute: expected <principal-id>"},
		{"mute with two ids", []string{"voice", "mute", "7", "9"}, "voice mute: expected <principal-id>"},
		{"mute a name", []string{"voice", "mute", "alice"}, "voice mute: principal-id must be a positive integer"},
		{"mute zero", []string{"voice", "mute", "0"}, "voice mute: principal-id must be a positive integer"},
		{"mute a negative id", []string{"voice", "mute", "--", "-7"}, "voice mute: principal-id must be a positive integer"},
		{"mute with an unknown flag", []string{"voice", "mute", "--loud", "7"}, "flag provided but not defined"},
		{"unmute with no id", []string{"voice", "unmute"}, "voice unmute: expected <principal-id>"},
		{"unmute a name", []string{"voice", "unmute", "alice"}, "voice unmute: principal-id must be a positive integer"},
		{"unmute with an unknown flag", []string{"voice", "unmute", "7", "--all"}, "flag provided but not defined"},
		{"mutes with an argument", []string{"voice", "mutes", "7"}, "voice mutes: takes no arguments"},
		{"mutes with an unknown flag", []string{"voice", "mutes", "--loud"}, "flag provided but not defined"},
		{"an unknown voice subcommand", []string{"voice", "silence", "7"}, `unknown voice subcommand "silence"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			fake := newVoicePrefsFake(t, volumes())
			stdout, _, err := runCLI(t, "", append(tt.args, "--server", fake.URL)...)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if requests, _, _ := fake.seen(); stdout != "" || len(requests) != 0 {
				t.Errorf("stdout = %q, requests = %v; want neither", stdout, requests)
			}
		})
	}
	t.Run("voice alone names the three", func(t *testing.T) {
		_, _, err := runCLI(t, "", "voice")
		if err == nil {
			t.Fatal("err = nil")
		}
		for _, want := range []string{"mute", "unmute", "mutes"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to name %q", err, want)
			}
		}
	})
}

func TestMuteVoiceVolume(t *testing.T) {
	full := make([]schema.VoiceVolumeV1, schema.MaxVoiceVolumes)
	for i := range full {
		full[i] = schema.VoiceVolumeV1{PrincipalID: int64(1000 + i), VolumePercent: 50}
	}
	tests := []struct {
		name        string
		in          schema.VoicePreferencesV1
		id          int64
		want        []schema.VoiceVolumeV1
		wantChanged bool
		wantErr     error
	}{
		{"new", volumes(), 7, []schema.VoiceVolumeV1{{PrincipalID: 7}}, true, nil},
		{"appended after the others", volumes(schema.VoiceVolumeV1{PrincipalID: 9, VolumePercent: 20}), 7, []schema.VoiceVolumeV1{{PrincipalID: 9, VolumePercent: 20}, {PrincipalID: 7}}, true, nil},
		{"turned down is remembered", volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 1}), 7, []schema.VoiceVolumeV1{{PrincipalID: 7, UnmutePercent: 1}}, true, nil},
		{"full volume is not remembered", volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: schema.MaxVoiceVolumePercent}), 7, []schema.VoiceVolumeV1{{PrincipalID: 7}}, true, nil},
		{"already muted", volumes(schema.VoiceVolumeV1{PrincipalID: 7}), 7, []schema.VoiceVolumeV1{{PrincipalID: 7}}, false, nil},
		{"already muted keeps what it remembers", volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 60}), 7, []schema.VoiceVolumeV1{{PrincipalID: 7, UnmutePercent: 60}}, false, nil},
		{"full, a new one", schema.VoicePreferencesV1{Volumes: full}, 7, full, false, errVoiceVolumesFull},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := append([]schema.VoiceVolumeV1{}, tt.in.Volumes...)
			got, changed, err := muteVoiceVolume(tt.in, tt.id)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if changed != tt.wantChanged || !reflect.DeepEqual(got.Volumes, tt.want) {
				t.Errorf("= %+v, changed %t; want %+v, changed %t", got.Volumes, changed, tt.want, tt.wantChanged)
			}
			if !reflect.DeepEqual(tt.in.Volumes, before) {
				t.Errorf("the argument was modified: %+v, was %+v", tt.in.Volumes, before)
			}
			if err == nil {
				if verr := got.Validate(); verr != nil {
					t.Errorf("the result does not validate: %v", verr)
				}
			}
		})
	}
}

func TestUnmuteVoiceVolume(t *testing.T) {
	tests := []struct {
		name        string
		in          schema.VoicePreferencesV1
		id          int64
		want        []schema.VoiceVolumeV1
		wantPercent int
		wantChanged bool
	}{
		{"no entry", volumes(), 7, []schema.VoiceVolumeV1{}, 100, false},
		{"someone else's entry", volumes(schema.VoiceVolumeV1{PrincipalID: 9}), 7, []schema.VoiceVolumeV1{{PrincipalID: 9}}, 100, false},
		{"turned down, not muted", volumes(schema.VoiceVolumeV1{PrincipalID: 7, VolumePercent: 40}), 7, []schema.VoiceVolumeV1{{PrincipalID: 7, VolumePercent: 40}}, 40, false},
		{"muted, nothing remembered", volumes(schema.VoiceVolumeV1{PrincipalID: 7}, schema.VoiceVolumeV1{PrincipalID: 9}), 7, []schema.VoiceVolumeV1{{PrincipalID: 9}}, 100, true},
		{"muted, the only entry", volumes(schema.VoiceVolumeV1{PrincipalID: 7}), 7, []schema.VoiceVolumeV1{}, 100, true},
		{"muted, a volume remembered", volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: 60}), 7, []schema.VoiceVolumeV1{{PrincipalID: 7, VolumePercent: 60}}, 60, true},
		{"muted, full volume remembered", volumes(schema.VoiceVolumeV1{PrincipalID: 7, UnmutePercent: schema.MaxVoiceVolumePercent}), 7, []schema.VoiceVolumeV1{}, 100, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := append([]schema.VoiceVolumeV1{}, tt.in.Volumes...)
			got, percent, changed := unmuteVoiceVolume(tt.in, tt.id)
			if changed != tt.wantChanged || percent != tt.wantPercent || !reflect.DeepEqual(got.Volumes, tt.want) {
				t.Errorf("= %+v, %d%%, changed %t; want %+v, %d%%, changed %t", got.Volumes, percent, changed, tt.want, tt.wantPercent, tt.wantChanged)
			}
			if !reflect.DeepEqual(tt.in.Volumes, before) {
				t.Errorf("the argument was modified: %+v, was %+v", tt.in.Volumes, before)
			}
			if verr := got.Validate(); verr != nil {
				t.Errorf("the result does not validate: %v", verr)
			}
		})
	}
}

func TestUsageMentionsVoiceMute(t *testing.T) {
	var out bytes.Buffer
	Usage(&out)
	for _, want := range []string{
		"conch voice mute [--server <url>] [--json] <principal-id>",
		"conch voice unmute [--server <url>] [--json] <principal-id>",
		"conch voice mutes [--server <url>] [--json]",
		"unmute_percent=",
		"you have not muted anyone in voice",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}
