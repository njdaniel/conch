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
	"github.com/njdaniel/conch/internal/cellhost"
)

func TestParseFlags(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"defaults", []string{"--dir", "d"}, ""},
		{"three cells", []string{"--dir", "d", "--cells", "3"}, ""},
		{"slugs", []string{"--dir", "d", "--slugs", "quokka,wombat"}, ""},
		{"fewer slugs than cells", []string{"--dir", "d", "--slugs", "quokka"}, "--slugs names 1"},
		{"more slugs than cells", []string{"--dir", "d", "--slugs", "quokka,wombat,numbat"}, "--slugs names 3"},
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
		{"admission on", []string{"--dir", "d", "--admission", "on"}, ""},
		{"admission off", []string{"--dir", "d", "--admission", "off"}, ""},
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

// TestNotActive: the error cellhostd ends with names each cell that is not
// active by its id, and no slug (T19, issue #3323).
func TestNotActive(t *testing.T) {
	err := notActive([]cellhost.Status{
		{ID: "c-00", Slug: "quokka", State: cellhost.StateActive},
		{ID: "c-01", Slug: "wombat", State: cellhost.StateQuarantined, Reason: cellhost.ReasonStoreOpen},
		{ID: "c-02", Slug: "numbat", State: cellhost.StateQuarantined, Reason: cellhost.ReasonStart},
	})
	const want = "not every cell became active: c-01 is quarantined (store_open_failed), c-02 is quarantined (start_failed)"
	if err.Error() != want {
		t.Fatalf("notActive = %q, want %q", err, want)
	}
}

// TestAdmissionFlag checks that --admission reaches the host's options: the
// default and "off" disable admission, "on" enables it. The host's own tests
// cover what admission does; this covers that the flag is not dropped.
func TestAdmissionFlag(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		wantDisabled bool
	}{
		{"default is off", []string{"--dir", "d"}, true},
		{"off", []string{"--dir", "d", "--admission", "off"}, true},
		{"on", []string{"--dir", "d", "--admission", "on"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := parseFlags(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if got := hostOptions(o).Admission.Disabled; got != tt.wantDisabled {
				t.Fatalf("Admission.Disabled = %v, want %v", got, tt.wantDisabled)
			}
		})
	}
}

// TestRunAdmissionValues runs the daemon with each value and stops it: both
// start, serve and stop cleanly.
func TestRunAdmissionValues(t *testing.T) {
	for _, v := range []string{"off", "on"} {
		t.Run(v, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pr, pw := io.Pipe()
			done := make(chan error, 1)
			go func() {
				err := run(ctx, []string{"--dir", t.TempDir(), "--cells", "2", "--admission", v}, pw)
				_ = pw.Close()
				done <- err
			}()
			addrs := map[string]string{}
			sc := bufio.NewScanner(pr)
			for len(addrs) < 2 && sc.Scan() {
				k, a, _ := strings.Cut(sc.Text(), " ")
				addrs[k] = "http://" + a
			}
			if addrs["front"] == "" {
				t.Fatalf("no listener reported (run: %v)", <-done)
			}
			getJSON(t, addrs["front"]+"/c/c00/healthz", "", http.StatusOK, nil)
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("run after stop: %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("cellhostd did not stop")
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
