//go:build unix

package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestAvatarSetFIFOReturnsWithoutContactingServer(t *testing.T) {
	isolateConfig(t)
	t.Setenv("CONCH_TOKEN", fakeToken)
	path := filepath.Join(t.TempDir(), "avatar.fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	var stdout, stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- RunWithStdin(context.Background(), []string{"avatar", "set", path, "--server", srv.URL}, strings.NewReader(""), &stdout, &stderr, "vtest")
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("error = %v, want a regular-file refusal", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("avatar set blocked while opening a FIFO")
	}
	if calls.Load() != 0 {
		t.Errorf("server calls = %d, want none", calls.Load())
	}
	if stdout.String() != "" || stderr.String() != "" {
		t.Errorf("stdout=%q stderr=%q; want both empty", stdout.String(), stderr.String())
	}
}
