package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/e2e/bench/benchwire"
)

func TestParseFlags(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"defaults", []string{"--dir", "d"}, ""},
		{"three cells", []string{"--dir", "d", "--cells", "3"}, ""},
		{"no dir", nil, "--dir is required"},
		{"zero cells", []string{"--dir", "d", "--cells", "0"}, "--cells"},
		{"all interfaces", []string{"--dir", "d", "--listen", ":8080"}, "not a loopback"},
		{"wildcard", []string{"--dir", "d", "--listen", "0.0.0.0:0"}, "not a loopback"},
		{"public ip", []string{"--dir", "d", "--listen", "192.0.2.1:0"}, "not a loopback"},
		{"localhost name", []string{"--dir", "d", "--listen", "localhost:0"}, "not a loopback"},
		{"hostname", []string{"--dir", "d", "--listen", "example.com:80"}, "not a loopback"},
		{"no port", []string{"--dir", "d", "--listen", "127.0.0.1"}, "--listen"},
		{"ipv6 loopback", []string{"--dir", "d", "--listen", "[::1]:0"}, ""},
		{"admin not loopback", []string{"--dir", "d", "--admin-listen", "0.0.0.0:0"}, "not a loopback"},
		{"admission on, not wired", []string{"--dir", "d", "--admission", "on"}, "#3285"},
		{"admission junk", []string{"--dir", "d", "--admission", "maybe"}, "want on or off"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseFlags(tt.args)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("parseFlags: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("parseFlags error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// TestStartSeedStop starts cellhostd on loopback with three cells, seeds
// through the admin route, uses a cell as its operator would, and stops it.
func TestStartSeedStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := run(ctx, []string{"--dir", t.TempDir(), "--cells", "3"}, pw)
		_ = pw.Close()
		done <- err
	}()

	addrs := map[string]string{}
	sc := bufio.NewScanner(pr)
	for len(addrs) < 2 && sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), " ")
		addrs[k] = "http://" + v
	}
	if addrs["front"] == "" || addrs["admin"] == "" {
		t.Fatalf("no listeners reported: %v (run: %v)", addrs, <-done)
	}

	var list benchwire.Communities
	getJSON(t, addrs["admin"]+benchwire.CommunitiesPath, "", http.StatusOK, &list)
	if len(list.Communities) != 3 {
		t.Fatalf("communities = %d, want 3", len(list.Communities))
	}
	for _, c := range list.Communities {
		base := addrs["front"] + "/c/" + c.Slug
		if c.OperatorToken == "" || c.OperatorID == 0 {
			t.Fatalf("%s: no operator seeded: %+v", c.Slug, c)
		}
		getJSON(t, base+"/healthz", "", http.StatusOK, nil)
		getJSON(t, base+"/v1/whoami", c.OperatorToken, http.StatusOK, nil)
	}
	// A token is good in its own cell only, and an unknown slug is a 404.
	getJSON(t, addrs["front"]+"/c/"+list.Communities[1].Slug+"/v1/whoami", list.Communities[0].OperatorToken, http.StatusUnauthorized, nil)
	getJSON(t, addrs["front"]+"/c/nope/healthz", "", http.StatusNotFound, nil)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run after stop: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("cellhostd did not stop")
	}
}

func getJSON(t *testing.T, url, token string, want int, out any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != want {
		t.Fatalf("GET %s = %d, want %d", url, resp.StatusCode, want)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}
