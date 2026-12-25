package cellhost

import (
	"context"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The I-45 rows of P2 (design 10-p2-cells.md §10.6, issue #3286), through
// real cells and a real listener: a login lockout and the socket cap are
// each cell's own, keyed by (community, name, address) and (community,
// cell credential), so neither ever reaches the same name or credential id
// in another community. P3 adds the account keys.

// TestLockoutIsPerCommunity: sam in bravo is locked out by wrong passwords;
// sam in alpha, a different person with the colliding name, still signs in.
func TestLockoutIsPerCommunity(t *testing.T) {
	world := newWorld(t)
	const alphaPassword, bravoPassword = "alpha's sam has this one", "bravo's sam has another" // #nosec G101 -- test members
	addMember(t, world[0].dir, "sam", alphaPassword)
	addMember(t, world[1].dir, "sam", bravoPassword)
	h := runHost(t, []CellSpec{specOf(world[0].slug, world[0].dir), specOf(world[1].slug, world[1].dir)}, Options{})
	client := &http.Client{Timeout: 30 * time.Second}
	status := func(slug, password string) int {
		t.Helper()
		resp, err := login(client, h.url, slug, "sam", password, netip.Addr{})
		if err != nil {
			t.Fatalf("%s's sign-in: %v", slug, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	// The per-name failure limit is 5 in 10 minutes (internal/server
	// login.go): the sixth wrong password, and then the right one, are
	// refused.
	for i := range 5 {
		if got := status("bravo", "not sam's password at all"); got != http.StatusUnauthorized {
			t.Fatalf("bravo's wrong password %d = %d, want 401", i, got)
		}
	}
	steps := []struct {
		slug, password string
		want           int
	}{
		{"bravo", "not sam's password at all", http.StatusTooManyRequests},
		{"bravo", bravoPassword, http.StatusTooManyRequests},
		{"alpha", alphaPassword, http.StatusOK},
		{"alpha", bravoPassword, http.StatusUnauthorized},
		{"alpha", alphaPassword, http.StatusOK},
	}
	for _, s := range steps {
		if got := status(s.slug, s.password); got != s.want {
			t.Errorf("sam in %s after bravo's lockout = %d, want %d", s.slug, got, s.want)
		}
	}
}

// TestSocketCapIsPerCellCredential: 32 sockets on alpha's credential 1 hold
// it at the cap; bravo's credential 1, a different credential with the
// colliding id, is at 0 and opens its own.
func TestSocketCapIsPerCellCredential(t *testing.T) {
	world := newWorld(t)
	h := runHost(t, []CellSpec{specOf(world[0].slug, world[0].dir), specOf(world[1].slug, world[1].dir)},
		Options{Admission: AdmissionOptions{InFlight: 64}})
	const maxSockets = 32 // internal/server socket_limit.go
	for range maxSockets {
		dialCell(t, h, "/c/alpha/v2/ws?channel=general", world[0].token)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, h.wsURL("/c/alpha/v2/ws?channel=general"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + world[0].token}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		_ = conn.CloseNow()
		t.Fatal("alpha's 33rd socket on one credential was accepted")
	}
	if resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("alpha's 33rd socket: %v, want 429", err)
	}
	// Bravo's credential 1 is at 0: all of its 32 open.
	for range maxSockets {
		dialCell(t, h, "/c/bravo/v2/ws?channel=general", world[1].token)
	}
}
