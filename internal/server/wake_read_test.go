package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// wakeCredential is one kind of credential a wake read may come with, made
// on a fresh fixture, and how to put its clock where a request would move
// it, or past one of its bounds.
type wakeCredential struct {
	name string
	// make signs in and returns the credential's id and token.
	make func(t *testing.T, f *operatorFixture) (int64, string)
	// due puts the clock where any use that counts would move it.
	due func(t *testing.T, f *operatorFixture, id int64)
	// idleBounded says it has an idle bound, which a wake read must still
	// enforce.
	idleBounded bool
	// guest says it is a guest's: the wake routes refuse it 403 (members
	// only, no private calls), after it has resolved.
	guest bool
}

func wakeCredentials() []wakeCredential {
	now := func() int64 { return time.Now().UnixMilli() }
	return []wakeCredential{
		{
			// A member's password sign-in renews (issue #439): what the
			// Android app keeps while notifications are on.
			name: "member renewable sign-in",
			make: func(t *testing.T, f *operatorFixture) (int64, string) {
				t.Helper()
				rec := f.login(t, "alice", alicePassword, "")
				if rec.Code != http.StatusOK {
					t.Fatalf("member login = %d %s", rec.Code, rec.Body)
				}
				res := decodeBody[schema.LoginResponseV1](t, rec)
				if res.Credential == nil || !res.Credential.Renews {
					t.Fatalf("member login credential = %+v, want a renewable one", res.Credential)
				}
				return res.Credential.ID, res.Token
			},
			due: func(t *testing.T, f *operatorFixture, id int64) {
				t.Helper()
				// Two days behind its renewal window: well past the step.
				f.exec(t, "UPDATE credentials SET expires_at = ? + renew_ms - ? WHERE id = ?",
					now(), (48 * time.Hour).Milliseconds(), id)
			},
		},
		{
			// An operator's browser session has an idle bound (issue #709).
			name: "idle-bounded operator session",
			make: func(t *testing.T, f *operatorFixture) (int64, string) {
				t.Helper()
				cred, tok := f.operatorSession(t, f.enrolOperator(t, f.root.ID))
				return cred.ID, tok
			},
			due: func(t *testing.T, f *operatorFixture, id int64) {
				t.Helper()
				past := now() - (30 * time.Minute).Milliseconds()
				f.exec(t, "UPDATE credentials SET created_at = ?, last_used_at = ? WHERE id = ?", past, past, id)
			},
			idleBounded: true,
		},
		{
			// A kept desktop sign-in's idle deadline moves on use (ADR-012).
			name: "kept sign-in",
			make: func(t *testing.T, f *operatorFixture) (int64, string) {
				t.Helper()
				kept := keptSignIn(t, f, f.enrolOperator(t, f.root.ID))
				return kept.Credential.ID, kept.Token
			},
			due: func(t *testing.T, f *operatorFixture, id int64) {
				t.Helper()
				day := (24 * time.Hour).Milliseconds()
				f.exec(t, "UPDATE credentials SET created_at = ?, last_used_at = ?, expires_at = ? WHERE id = ?",
					now()-3*day, now()-2*day, now()-3*day+schema.KeptOperatorSignInHardSeconds*1000, id)
			},
			idleBounded: true,
		},
		{
			// A guest's credential has an idle bound (issue #705).
			name: "guest",
			make: func(t *testing.T, f *operatorFixture) (int64, string) {
				t.Helper()
				g := newGuest(t, f.srv, "visitor", time.Hour, 12*time.Hour)
				return g.Credential.ID, g.Token
			},
			due: func(t *testing.T, f *operatorFixture, id int64) {
				t.Helper()
				past := now() - (30 * time.Minute).Milliseconds()
				f.exec(t, "UPDATE credentials SET created_at = ?, last_used_at = ? WHERE id = ?", past, past, id)
			},
			idleBounded: true,
			guest:       true,
		},
	}
}

// wakeClock is everything a use may move on a credential: its expiry, its
// last use and the kept sign-in's renewal audit.
func wakeClock(t *testing.T, f *operatorFixture, id int64) string {
	t.Helper()
	return f.queryString(t, fmt.Sprintf(
		"SELECT COALESCE(expires_at, 0) || '/' || COALESCE(last_used_at, 0) || '/' || COALESCE(kept_renewal_audited_at, 0) FROM credentials WHERE id = %d", id))
}

// A read a push wake makes (the pending feed, v1 and v2, and the current
// call) moves no credential's idle or renewal clock, whatever kind of
// credential it comes with; any other request still does (issue #2876,
// mobile-notifications.md Q5). The wake routes are decided by the server:
// there is no marker a client could send, so the same request "with the
// marker" is the wake route and "without" is any other.
func TestWakeReadsDoNotRenew(t *testing.T) {
	routes := []struct {
		method, path string
		renew        bool
	}{
		{http.MethodGet, "/v2/notifications/pending", false},
		{http.MethodGet, "/v1/notifications/pending", false},
		{http.MethodGet, "/v1/calls/current", false},
		// HEAD reaches the GET route, so it is a wake read too.
		{http.MethodHead, "/v2/notifications/pending", false},
		{http.MethodGet, "/v1/whoami", true},
		{http.MethodGet, "/v1/channels", true},
	}
	for _, kind := range wakeCredentials() {
		for _, rt := range routes {
			t.Run(kind.name+" "+rt.method+" "+rt.path, func(t *testing.T) {
				f := newOperatorFixture(t)
				id, tok := kind.make(t, f)
				kind.due(t, f, id)
				before := wakeClock(t, f, id)
				rec := f.send(t, rt.method, rt.path, tok, "", "")
				// The status is the route's (an operator is not a member of
				// the feed); the credential resolved either way. A guest
				// reaches no wake route.
				switch {
				case rec.Code == http.StatusUnauthorized:
					t.Fatalf("%s %s = 401, want the credential to resolve", rt.method, rt.path)
				case kind.guest && !rt.renew && rec.Code != http.StatusForbidden:
					t.Errorf("guest %s %s = %d, want 403", rt.method, rt.path, rec.Code)
				}
				after := wakeClock(t, f, id)
				if moved := before != after; moved != rt.renew {
					t.Errorf("%s %s moved the clock = %v (%s -> %s), want %v", rt.method, rt.path, moved, before, after, rt.renew)
				}
			})
		}
	}
}

// A wake read still refuses a credential past its hard bound or, when it has
// one, its idle bound: not renewing is not a way around expiry.
func TestWakeReadsEnforceBounds(t *testing.T) {
	bounds := []struct {
		name     string
		idleOnly bool
		age      func(t *testing.T, f *operatorFixture, id int64)
	}{
		{"past its hard bound", false, func(t *testing.T, f *operatorFixture, id int64) {
			f.exec(t, "UPDATE credentials SET expires_at = ? WHERE id = ?", time.Now().UnixMilli(), id)
		}},
		{"past its idle bound", true, func(t *testing.T, f *operatorFixture, id int64) {
			at := time.Now().UnixMilli()
			f.exec(t, "UPDATE credentials SET created_at = ? - idle_ms - 1000, last_used_at = ? - idle_ms - 1000 WHERE id = ?", at, at, id)
		}},
		{"revoked", false, func(t *testing.T, f *operatorFixture, id int64) {
			f.exec(t, "UPDATE credentials SET revoked_at = ? WHERE id = ?", time.Now().UnixMilli(), id)
		}},
		{"of a disabled principal", false, func(t *testing.T, f *operatorFixture, id int64) {
			f.exec(t, "UPDATE principals SET disabled_at = ? WHERE id = (SELECT principal_id FROM credentials WHERE id = ?)", time.Now().UnixMilli(), id)
		}},
	}
	for _, kind := range wakeCredentials() {
		for _, b := range bounds {
			if b.idleOnly && !kind.idleBounded {
				continue
			}
			for _, path := range []string{"/v2/notifications/pending", "/v1/notifications/pending", "/v1/calls/current"} {
				t.Run(kind.name+" "+b.name+" "+path, func(t *testing.T) {
					f := newOperatorFixture(t)
					id, tok := kind.make(t, f)
					b.age(t, f, id)
					before := wakeClock(t, f, id)
					if rec := f.send(t, http.MethodGet, path, tok, "", ""); rec.Code != http.StatusUnauthorized {
						t.Errorf("GET %s = %d, want 401", path, rec.Code)
					}
					if after := wakeClock(t, f, id); after != before {
						t.Errorf("a refused wake read moved the clock: %s -> %s", before, after)
					}
				})
			}
		}
	}
}

// Every wake route is a registered, authenticated GET: a name that matched
// nothing would silently leave the real route renewing.
func TestWakeReadRoutesAreRegisteredReads(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	for pattern := range wakeReadRoutes {
		rt, ok := f.srv.routeByPattern[pattern]
		if !ok {
			t.Errorf("wake route %q is not registered", pattern)
			continue
		}
		if !strings.HasPrefix(pattern, http.MethodGet+" ") || rt.access == accessExempt || isSocketRoute(pattern) {
			t.Errorf("wake route %q must be an authenticated REST GET", pattern)
		}
	}
	// Every version of the pending feed is a wake read: a new one added
	// without joining the set would renew on every wake.
	for pattern := range f.srv.routeByPattern {
		if strings.HasSuffix(pattern, "/notifications/pending") && !wakeReadRoutes[pattern] {
			t.Errorf("pending feed route %q is not in wakeReadRoutes", pattern)
		}
	}
}
