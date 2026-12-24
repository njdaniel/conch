package cellhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The host's shared password-hash pools, through real cells and a real
// listener (design 10-p2-cells.md §10.4.3, issue #3284).

// productionRecord is password hashed as conchd stores it, at the
// production Argon2id parameters (internal/server/password.go), so a
// sign-in verifies it with one hash and no upgrade.
func productionRecord(t *testing.T, password string) string {
	t.Helper()
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		t.Fatal(err)
	}
	key := argon2.IDKey([]byte(password), salt, 3, 64*1024, 1, 32)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, 64*1024, 3, 1,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

// addMember adds a person with password to the cell in dir.
func addMember(t *testing.T, dir, name, password string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	p, err := st.CreatePrincipal(ctx, store.PrincipalHuman, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetPassword(ctx, "system", p.ID, productionRecord(t, password), "test", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// login posts one sign-in to the cell at slug. forwarded, when valid, is
// the client address a trusted proxy names (over HTTPS), so a flood can
// come from many addresses and meet the hash pool, not the per-address
// limits.
func login(client *http.Client, base, slug, name, password string, forwarded netip.Addr) (*http.Response, error) {
	body, err := json.Marshal(schema.LoginRequestV1{Name: name, Password: password}) // #nosec G117 -- a test sign-in's request body
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, base+"/c/"+slug+"/v1/login", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if forwarded.IsValid() {
		req.Header.Set("X-Forwarded-For", forwarded.String())
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	return client.Do(req)
}

// TestHashShareFloodCannotStarve: alpha floods its own sign-in with wrong
// passwords from a goroutine pool, far past its share of the host's
// anonymous hash pool. Alpha's excess is refused 429 with Retry-After, and
// every one of bravo's valid sign-ins succeeds. The bound is on slots, not
// wall time: across the host at most 2 hashes run at once (the memory
// bound), alpha never holds both, and bravo's sign-in never waits for a
// slot (§10.4.3, N = 2: "runs at once: the flooder can hold only one
// slot").
func TestHashShareFloodCannotStarve(t *testing.T) {
	world := newWorld(t)
	const bravoName, bravoPassword = "bea", "a long and unremarkable sentence" // #nosec G101 -- a test cell's member
	addMember(t, world[1].dir, bravoName, bravoPassword)
	var specs []CellSpec
	for _, c := range world {
		spec := specOf(c.slug, c.dir)
		spec.Config.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
		specs = append(specs, spec)
	}
	// Admission wide enough that the flood meets the hash pool, not the
	// in-flight budget.
	h := runHost(t, specs, Options{Admission: AdmissionOptions{InFlight: 64}})
	alpha, bravo := fairshare.Community(string(specs[0].ID)), fairshare.Community(string(specs[1].ID))
	client := &http.Client{Timeout: 30 * time.Second}

	signIn := func() {
		t.Helper()
		resp, err := login(client, h.url, "bravo", bravoName, bravoPassword, netip.Addr{})
		if err != nil {
			t.Fatalf("bravo's sign-in: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("bravo's sign-in during alpha's flood = %d, want 200", resp.StatusCode)
		}
	}
	// Bravo signs in once first, so it is active (within W) for the whole
	// flood, and alpha's share is one slot from the start: there is no
	// preemption of a slot alpha borrowed while alone (§10.4.2).
	signIn()

	// The sampler: one snapshot of both keys at a time.
	stop := make(chan struct{})
	var samples atomic.Int64
	var sampled sync.WaitGroup
	var violation atomic.Value
	sampled.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			u := h.services.AnonymousHashUsage(alpha, bravo)
			samples.Add(1)
			switch {
			case u[0].Holding+u[1].Holding > 2:
				violation.Store(fmt.Sprintf("%d hashes ran at once across the host", u[0].Holding+u[1].Holding))
			case u[0].Holding > 1:
				violation.Store(fmt.Sprintf("alpha held %d slots while bravo was active", u[0].Holding))
			case u[1].Waiting > 0:
				violation.Store("bravo's sign-in waited for a slot")
			case u[0].Waiting > 4:
				violation.Store(fmt.Sprintf("alpha queued %d, above its bound of 4", u[0].Waiting))
			}
			time.Sleep(200 * time.Microsecond)
		}
	})

	// The flood: 12 at once against a share of 1 running and 4 queued.
	var flooded sync.WaitGroup
	var next atomic.Uint32
	var ok429, retryAfter, other atomic.Int64
	floodCtx, endFlood := context.WithCancel(context.Background())
	for range 12 {
		flooded.Go(func() {
			for floodCtx.Err() == nil {
				n := next.Add(1)
				addr := netip.AddrFrom4([4]byte{10, byte(n >> 16 & 0xff), byte(n >> 8 & 0xff), byte(n & 0xff)})
				resp, err := login(client, h.url, "alpha", fmt.Sprintf("nobody%d", n), "not the password at all", addr)
				if err != nil {
					other.Add(1)
					continue
				}
				_ = resp.Body.Close()
				switch resp.StatusCode {
				case http.StatusTooManyRequests:
					ok429.Add(1)
					if resp.Header.Get("Retry-After") == "1" {
						retryAfter.Add(1)
					}
				case http.StatusUnauthorized:
				default:
					other.Add(1)
				}
			}
		})
	}
	waitFor(t, "alpha's flood to be refused", func() bool { return ok429.Load() > 0 })
	const signIns = 4
	for range signIns {
		signIn()
	}
	endFlood()
	flooded.Wait()
	close(stop)
	sampled.Wait()

	if v := violation.Load(); v != nil {
		t.Error(v)
	}
	if samples.Load() == 0 {
		t.Error("the pool was never sampled")
	}
	if ok429.Load() != retryAfter.Load() {
		t.Errorf("%d of alpha's %d refusals had no Retry-After: 1", ok429.Load()-retryAfter.Load(), ok429.Load())
	}
	if n := other.Load(); n != 0 {
		t.Errorf("%d of alpha's flood requests got neither 401 nor 429", n)
	}
}

// TestHashShareKeys: each cell's work is charged to its community's key, by
// its id, and FairShareDisabled charges every cell to one key.
func TestHashShareKeys(t *testing.T) {
	specs := []CellSpec{
		{ID: idOf("alpha"), Slug: "alpha", Dir: t.TempDir()},
		{ID: idOf("bravo"), Slug: "bravo", Dir: t.TempDir()},
	}
	tests := []struct {
		name     string
		disabled bool
		same     bool
	}{
		{"fair share: each cell its own key", false, false},
		{"disabled: one key for every cell", true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, err := New(specs, Options{FairShareDisabled: tc.disabled})
			if err != nil {
				t.Fatal(err)
			}
			a, b := h.shareKey(idOf("alpha")), h.shareKey(idOf("bravo"))
			if a.IsZero() || b.IsZero() {
				t.Fatal("a cell has the zero key")
			}
			if (a == b) != tc.same {
				t.Errorf("alpha's key %v, bravo's %v; same = %v, want %v", a, b, a == b, tc.same)
			}
			if !tc.disabled && a != fairshare.Community(string(idOf("alpha"))) {
				t.Errorf("alpha's key = %v, want its community id, never its slug", a)
			}
		})
	}
}
