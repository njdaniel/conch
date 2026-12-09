package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

var avatarTestDocument = schema.PrincipalAvatarV1{
	PrincipalID: 7,
	SHA256:      strings.Repeat("a", 64),
	MediaType:   schema.AvatarMediaType,
	Width:       256,
	Height:      256,
	Size:        4,
	CreatedAt:   schema.NewTimestamp(time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)),
}

func writeAvatarWhoAmI(t *testing.T, w http.ResponseWriter, avatarSHA string) {
	t.Helper()
	_ = json.NewEncoder(w).Encode(schema.WhoAmIResponseV1{
		ID: 7, Kind: schema.PrincipalHuman, Name: "alice", Role: schema.RoleMember, AvatarSHA256: avatarSHA,
	})
}

func writeAvatarSource(t *testing.T, body []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAvatarSetSendsRawBytesAndPrintsResult(t *testing.T) {
	body := []byte{0, 1, 2, 0xff}
	tests := []struct {
		name   string
		asJSON bool
	}{
		{name: "text"},
		{name: "json", asJSON: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			var uploads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/whoami":
					writeAvatarWhoAmI(t, w, "")
				case r.Method == http.MethodPut && r.URL.Path == "/v1/principals/7/avatar":
					uploads.Add(1)
					got, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					if !bytes.Equal(got, body) {
						t.Errorf("upload body = %v, want %v", got, body)
					}
					if got := r.Header.Get("Content-Type"); got != "application/octet-stream" {
						t.Errorf("Content-Type = %q", got)
					}
					_ = json.NewEncoder(w).Encode(avatarTestDocument)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			args := []string{"avatar", "set", writeAvatarSource(t, body), "--server", srv.URL}
			if tt.asJSON {
				args = append(args, "--json")
			}
			stdout, stderr, err := runCLI(t, "", args...)
			if err != nil {
				t.Fatal(err)
			}
			if uploads.Load() != 1 || stderr != "" {
				t.Fatalf("uploads=%d stderr=%q", uploads.Load(), stderr)
			}
			if tt.asJSON {
				dec := json.NewDecoder(strings.NewReader(stdout))
				dec.DisallowUnknownFields()
				var got schema.PrincipalAvatarV1
				if err := dec.Decode(&got); err != nil {
					t.Fatalf("decode --json output %q: %v", stdout, err)
				}
				if got.PrincipalID != 7 || got.SHA256 != avatarTestDocument.SHA256 || got.Size != 4 {
					t.Errorf("document = %+v", got)
				}
				return
			}
			want := "set avatar for principal 7: image/png 256x256 4 bytes sha256 " + avatarTestDocument.SHA256 + " created 2026-12-06T12:00:00.000Z\n"
			if stdout != want {
				t.Errorf("stdout = %q, want %q", stdout, want)
			}
		})
	}
}

func TestAvatarSetSizeLimit(t *testing.T) {
	tests := []struct {
		name      string
		size      int64
		wantCalls int32
		wantErr   bool
	}{
		{name: "exact limit is sent", size: schema.MaxAvatarUploadBytes, wantCalls: 2},
		{name: "over limit is refused locally", size: schema.MaxAvatarUploadBytes + 1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method == http.MethodGet && r.URL.Path == "/v1/whoami" {
					writeAvatarWhoAmI(t, w, "")
					return
				}
				_ = json.NewEncoder(w).Encode(avatarTestDocument)
			}))
			defer srv.Close()
			path := writeAvatarSource(t, []byte{1})
			if err := os.Truncate(path, tt.size); err != nil {
				t.Fatal(err)
			}
			stdout, _, err := runCLI(t, "", "avatar", "set", path, "--server", srv.URL)
			if calls.Load() != tt.wantCalls {
				t.Errorf("calls=%d, want %d", calls.Load(), tt.wantCalls)
			}
			if !tt.wantErr {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "2 MiB") || !strings.Contains(err.Error(), "2097152") {
				t.Fatalf("error = %v, want the 2 MiB limit", err)
			}
			if stdout != "" {
				t.Errorf("stdout=%q; want no output", stdout)
			}
		})
	}
}

func TestAvatarSetServerRefusalsAreOneLine(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		code     string
		retry    int
		header   string
		wantWait string
	}{
		{name: "invalid", status: http.StatusBadRequest, code: schema.ErrorCodeAvatarInvalid},
		{name: "too large", status: http.StatusRequestEntityTooLarge, code: "file_too_large"},
		{name: "rate limited with wait", status: http.StatusTooManyRequests, code: schema.ErrorCodeRateLimited, retry: 12, header: "90", wantWait: "wait 90s"},
		{name: "busy with wait", status: http.StatusServiceUnavailable, code: schema.ErrorCodeAvatarBusy, retry: 2, wantWait: "wait 2s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/whoami" {
					writeAvatarWhoAmI(t, w, "")
					return
				}
				if tt.header != "" {
					w.Header().Set("Retry-After", tt.header)
				}
				w.WriteHeader(tt.status)
				_ = json.NewEncoder(w).Encode(schema.Error{Code: tt.code, Message: "refused\n\x1b[31m", RetryAfterSeconds: tt.retry})
			}))
			defer srv.Close()
			stdout, _, err := runCLI(t, "", "avatar", "set", writeAvatarSource(t, []byte("image")), "--server", srv.URL)
			if err == nil || !strings.Contains(err.Error(), tt.code) {
				t.Fatalf("error = %v, want code %s", err, tt.code)
			}
			line := ErrorLine(err)
			if strings.Contains(line, "\n") || strings.Contains(line, "\x1b") {
				t.Errorf("error line is not safe single-line output: %q", line)
			}
			if tt.wantWait != "" && !strings.Contains(line, tt.wantWait) {
				t.Errorf("error = %q, want %q", line, tt.wantWait)
			}
			if stdout != "" {
				t.Errorf("stdout = %q", stdout)
			}
		})
	}
}

func TestAvatarRemoveIsIdempotent(t *testing.T) {
	tests := []struct {
		name      string
		avatarSHA string
		want      string
	}{
		{name: "existing avatar", avatarSHA: strings.Repeat("b", 64), want: "removed (or none was set)\n"},
		{name: "none already set", want: "removed (or none was set)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			var deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/whoami":
					writeAvatarWhoAmI(t, w, tt.avatarSHA)
				case r.Method == http.MethodDelete && r.URL.Path == "/v1/principals/7/avatar":
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			stdout, stderr, err := runCLI(t, "", "avatar", "remove", "--server", srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			if deletes.Load() != 1 || stdout != tt.want || stderr != "" {
				t.Errorf("deletes=%d stdout=%q stderr=%q, want %q", deletes.Load(), stdout, stderr, tt.want)
			}
		})
	}
}

func avatarTestSHA256(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func avatarShowTestServer(t *testing.T, body []byte, etag string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/whoami":
			writeAvatarWhoAmI(t, w, avatarTestSHA256(body))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/principals/7/avatar":
			if etag != "" {
				w.Header().Set("ETag", etag)
			}
			_, _ = w.Write(body)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAvatarShowVerifiesETagBeforeWriting(t *testing.T) {
	body := []byte{0x89, 'P', 'N', 'G', 0, 1, 2, 3}
	tests := []struct {
		name     string
		etag     string
		existing bool
		wantErr  string
	}{
		{name: "hash matches", etag: `"` + avatarTestSHA256(body) + `"`},
		{name: "hash mismatch", etag: `"` + avatarTestSHA256([]byte("other")) + `"`, wantErr: "do not match the ETag"},
		{name: "hash mismatch preserves an existing file", etag: `"` + avatarTestSHA256([]byte("other")) + `"`, existing: true, wantErr: "do not match the ETag"},
		{name: "malformed etag", etag: "not-a-hash", wantErr: "invalid ETag"},
		{name: "missing etag", wantErr: "invalid ETag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			srv := avatarShowTestServer(t, body, tt.etag)
			output := filepath.Join(t.TempDir(), "me.png")
			if tt.existing {
				if err := os.WriteFile(output, []byte("precious"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			stdout, stderr, err := runCLI(t, "", "avatar", "show", "--out", output, "--server", srv.URL)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				if tt.existing {
					got, readErr := os.ReadFile(output) // #nosec G304 -- the test named this temporary file
					if readErr != nil || string(got) != "precious" {
						t.Errorf("existing output = %q, %v; want its original contents", got, readErr)
					}
				} else if _, statErr := os.Stat(output); !os.IsNotExist(statErr) {
					t.Errorf("output exists after failed verification: %v", statErr)
				}
				if stdout != "" {
					t.Errorf("stdout = %q", stdout)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, readErr := os.ReadFile(output) // #nosec G304 -- the test named this temporary file
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !bytes.Equal(got, body) || stdout != "wrote "+output+"\n" || stderr != "" {
				t.Errorf("bytes=%v stdout=%q stderr=%q", got, stdout, stderr)
			}
		})
	}
}

func TestAvatarShowRefusesExistingOutput(t *testing.T) {
	body := []byte("avatar")
	tests := []struct {
		name    string
		symlink bool
	}{
		{name: "existing file"},
		{name: "symbolic link", symlink: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			dir := t.TempDir()
			output := filepath.Join(dir, "me.png")
			target := output
			if tt.symlink {
				target = filepath.Join(dir, "target.png")
				if err := os.Symlink(target, output); err != nil {
					t.Skip("symbolic links are not available: ", err)
				}
			}
			if err := os.WriteFile(target, []byte("precious"), 0o600); err != nil {
				t.Fatal(err)
			}
			srv := avatarShowTestServer(t, body, `"`+avatarTestSHA256(body)+`"`)
			stdout, stderr, err := runCLI(t, "", "avatar", "show", "--out", output, "--server", srv.URL)
			if err == nil || !strings.Contains(err.Error(), "already exists") {
				t.Fatalf("error = %v, want an existing-output refusal", err)
			}
			got, readErr := os.ReadFile(target) // #nosec G304 -- the test named this temporary file
			if readErr != nil || string(got) != "precious" {
				t.Errorf("existing contents = %q, %v; want precious", got, readErr)
			}
			if stdout != "" || stderr != "" {
				t.Errorf("stdout=%q stderr=%q; want both empty", stdout, stderr)
			}
			if tt.symlink {
				info, lstatErr := os.Lstat(output)
				if lstatErr != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Errorf("output is no longer a symbolic link: %v, %v", info, lstatErr)
				}
			}
		})
	}
}

type partialAvatarWriter struct {
	io.WriteCloser
	written int
}

func (w *partialAvatarWriter) Write(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	n, err := w.WriteCloser.Write(p)
	w.written += n
	if err != nil {
		return n, err
	}
	return n, errors.New("forced avatar write failure")
}

func TestAvatarShowRemovesPartialFileAfterWriteFailure(t *testing.T) {
	isolateConfig(t)
	t.Setenv("CONCH_TOKEN", fakeToken)
	body := []byte("avatar")
	srv := avatarShowTestServer(t, body, `"`+avatarTestSHA256(body)+`"`)
	oldCreate := createAvatarOutput
	var partial *partialAvatarWriter
	createAvatarOutput = func(output string) (io.WriteCloser, func(bool), error) {
		out, done, err := oldCreate(output)
		if err != nil {
			return nil, nil, err
		}
		partial = &partialAvatarWriter{WriteCloser: out}
		return partial, done, nil
	}
	t.Cleanup(func() { createAvatarOutput = oldCreate })
	output := filepath.Join(t.TempDir(), "me.png")
	stdout, stderr, err := runCLI(t, "", "avatar", "show", "--out", output, "--server", srv.URL)
	if err == nil || !strings.Contains(err.Error(), "forced avatar write failure") {
		t.Fatalf("error = %v, want the write failure", err)
	}
	if partial == nil || partial.written == 0 {
		t.Fatal("the test did not write a partial avatar")
	}
	if _, statErr := os.Stat(output); !os.IsNotExist(statErr) {
		t.Errorf("partial output remains after the failed write: %v", statErr)
	}
	if stdout != "" || stderr != "" {
		t.Errorf("stdout=%q stderr=%q; want both empty", stdout, stderr)
	}
}

func TestAdminPrincipalAvatarRemove(t *testing.T) {
	tests := []struct {
		name      string
		yes       bool
		status    int
		response  any
		wantCalls int32
		wantOut   string
		wantErr   string
		wantPerm  string
	}{
		{name: "confirmed with yes", yes: true, status: http.StatusNoContent, wantCalls: 1, wantOut: "removed principal 7's avatar (or none was set)\n"},
		{name: "noninteractive needs yes", wantCalls: 0, wantErr: "--yes"},
		{name: "permission denied", yes: true, status: http.StatusForbidden,
			response:  schema.Error{Code: schema.ErrorCodePermissionDenied, Message: "permission required", Permission: schema.PermManageMembers},
			wantCalls: 1, wantErr: schema.ErrorCodePermissionDenied, wantPerm: string(schema.PermManageMembers)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodDelete || r.URL.Path != "/v1/principals/7/avatar" {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tt.status)
				if tt.response != nil {
					_ = json.NewEncoder(w).Encode(tt.response)
				}
			}))
			defer srv.Close()
			args := []string{"admin", "principal", "avatar-remove", "7", "--server", srv.URL}
			if tt.yes {
				args = append(args, "--yes")
			}
			stdout, _, err := runCLI(t, "yes\n", args...)
			if calls.Load() != tt.wantCalls || stdout != tt.wantOut {
				t.Fatalf("calls=%d stdout=%q, want calls=%d stdout=%q (err=%v)", calls.Load(), stdout, tt.wantCalls, tt.wantOut, err)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(ErrorLine(err), tt.wantPerm) {
				t.Fatalf("error = %v, want %q and permission %q", err, tt.wantErr, tt.wantPerm)
			}
			if strings.Contains(ErrorLine(err), "\n") {
				t.Errorf("error is not one line: %q", ErrorLine(err))
			}
		})
	}
}

func TestUsageAndHelpListAvatarCommands(t *testing.T) {
	var usage strings.Builder
	Usage(&usage)
	help, _, err := runCLI(t, "", "help")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"conch avatar set [--server <url>] [--json] <file>",
		"conch avatar remove [--server <url>]",
		"conch avatar show [--server <url>] --out <file>",
		"conch admin principal avatar-remove [--server <url>] [--json] [--yes] <id>",
	} {
		if !strings.Contains(usage.String(), want) || !strings.Contains(help, want) {
			t.Errorf("usage or help lacks %q", want)
		}
	}
}
