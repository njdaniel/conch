package cells

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func (f *fixture) upload(prefix, tok, content string) schema.FileV1 {
	f.t.Helper()
	a := f.do(http.MethodPost, prefix+"/v2/channels/general/files?filename=note.txt", tok, []byte(content))
	if a.code != http.StatusCreated {
		f.t.Fatalf("upload %s = %d %s", prefix, a.code, a.body)
	}
	var fv schema.FileV1
	if err := json.Unmarshal(a.body, &fv); err != nil {
		f.t.Fatal(err)
	}
	return fv
}

// TestIsolationCollidingIDs: with every id colliding, no read or write
// crosses cells, for a credential, a principal, a channel, a file and a
// push subscription.
func TestIsolationCollidingIDs(t *testing.T) {
	f := newFixture(t)
	// First use mints shadows. Ann's in alpha and Ben's in bravo both get id 1.
	f.whoami("/c/alpha/v1/whoami", f.annTok)
	f.whoami("/c/bravo/v1/whoami", f.benTok)
	f.whoami("/c/bravo/v1/whoami", f.annTok) // ann's bravo shadow: id 2
	annShadowA := f.shadowOf(f.alpha, f.annCred.ID)
	benShadowB := f.shadowOf(f.bravo, f.benCred.ID)
	if annShadowA.ID != benShadowB.ID {
		t.Fatalf("shadow ids do not collide: %d %d", annShadowA.ID, benShadowB.ID)
	}
	fa := f.upload("/c/alpha", f.annTok, "alpha file bytes")
	fb := f.upload("/c/bravo", f.benTok, "bravo file bytes")
	if fa.ID != fb.ID {
		t.Fatalf("file ids do not collide: %d %d", fa.ID, fb.ID)
	}
	regA, err := f.alpha.Store.CreatePushRegistration(f.ctx, annShadowA.ID, pushTarget("a"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	regB, err := f.bravo.Store.CreatePushRegistration(f.ctx, benShadowB.ID, pushTarget("b"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Push ids are random; make them collide on purpose.
	if _, err := f.bravo.side.ExecContext(f.ctx, `UPDATE push_registrations SET id = ? WHERE id = ?`, regA.ID, regB.ID); err != nil {
		t.Fatal(err)
	}
	pushID := regA.ID
	fileA, fileB := fmt.Sprintf("/c/alpha/v2/files/%d", fa.ID), fmt.Sprintf("/c/bravo/v2/files/%d", fb.ID)

	tests := []struct {
		name, method, path, tok string
		body                    any
		wantCode                int
		want, notWant           string
	}{
		// credential
		{name: "credential: ben's instance credential is no member of alpha", method: "GET", path: "/c/alpha/v1/whoami", tok: f.benTok, wantCode: 404},
		{name: "credential: ann's shadow bearer is not a credential at the router", method: "GET", path: "/c/alpha/v1/whoami", tok: "SHADOW", wantCode: 401},
		{name: "credential: ben lists only his bravo credential", method: "GET", path: "/c/bravo/v1/credentials/mine", tok: f.benTok, wantCode: 200, want: `"id":1,"label":"shadow"`, notWant: `"id":2`},
		// principal
		{name: "principal: alpha's 1 is ann", method: "GET", path: "/c/alpha/v1/whoami", tok: f.annTok, wantCode: 200, want: `"name":"ann"`},
		{name: "principal: bravo's 1 is ben", method: "GET", path: "/c/bravo/v1/whoami", tok: f.benTok, wantCode: 200, want: `"name":"ben"`},
		{name: "principal: ann in bravo is 2", method: "GET", path: "/c/bravo/v1/whoami", tok: f.annTok, wantCode: 200, want: `"id":2`},
		// channel
		{name: "channel: alpha general holds alpha's message only", method: "GET", path: "/c/alpha/v1/channels/general/messages", tok: f.annTok, wantCode: 200, want: "alpha secret", notWant: "bravo secret"},
		{name: "channel: bravo general holds bravo's message only", method: "GET", path: "/c/bravo/v1/channels/general/messages", tok: f.benTok, wantCode: 200, want: "bravo secret", notWant: "alpha secret"},
		{name: "channel: ann is in alpha general but not bravo general", method: "GET", path: "/c/bravo/v1/channels/general/messages", tok: f.annTok, wantCode: 404},
		// file
		{name: "file: alpha's file 1", method: "GET", path: fileA, tok: f.annTok, wantCode: 200, want: "alpha file bytes"},
		{name: "file: bravo's file 1", method: "GET", path: fileB, tok: f.benTok, wantCode: 200, want: "bravo file bytes"},
		{name: "file: ben cannot reach alpha's file 1", method: "GET", path: fileA, tok: f.benTok, wantCode: 404, notWant: "alpha file bytes"},
		{name: "file: ann in bravo cannot read bravo's file 1", method: "GET", path: fileB, tok: f.annTok, wantCode: 404, notWant: "bravo file bytes"},
		// push
		{name: "push: ben sees the colliding id in bravo", method: "GET", path: "/c/bravo/v1/push/registrations/mine", tok: f.benTok, wantCode: 200, want: pushID},
		{name: "push: ann in bravo sees none", method: "GET", path: "/c/bravo/v1/push/registrations/mine", tok: f.annTok, wantCode: 200, notWant: pushID},
		{name: "push: ben deletes bravo's registration", method: "DELETE", path: "/c/bravo/v1/push/registrations/" + pushID, tok: f.benTok, wantCode: 204},
		// writes
		{name: "write: ben posts in bravo", method: "POST", path: "/c/bravo/v1/channels/general/messages", tok: f.benTok,
			body: schema.PostMessageRequestV1{AuthorID: f.benB, Body: "bravo again"}, wantCode: 201},
		{name: "write: ben's post is not in alpha", method: "GET", path: "/c/alpha/v1/channels/general/messages", tok: f.annTok, wantCode: 200, notWant: "bravo again"},
	}
	shadowBearer := f.rt.bearers[bearerKey{f.alpha.ID, annShadowA.ID}]
	if shadowBearer == "" {
		t.Fatal("no cached shadow bearer")
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tok := tc.tok
			if tok == "SHADOW" {
				tok = shadowBearer
			}
			a := f.do(tc.method, tc.path, tok, tc.body)
			if a.code != tc.wantCode {
				t.Fatalf("%s %s = %d, want %d: %s", tc.method, tc.path, a.code, tc.wantCode, a.body)
			}
			if tc.want != "" && !bytes.Contains(a.body, []byte(tc.want)) {
				t.Errorf("body lacks %q: %s", tc.want, a.body)
			}
			if tc.notWant != "" && bytes.Contains(a.body, []byte(tc.notWant)) {
				t.Errorf("body has %q: %s", tc.notWant, a.body)
			}
		})
	}
	// The delete in bravo left alpha's registration with the same id alone.
	if live, err := f.alpha.Store.PushRegistrationLive(f.ctx, pushID, time.Now()); err != nil || !live {
		t.Errorf("alpha's push registration live = %v, %v; want true", live, err)
	}
	if live, err := f.bravo.Store.PushRegistrationLive(f.ctx, pushID, time.Now()); err != nil || live {
		t.Errorf("bravo's push registration live = %v, %v; want false", live, err)
	}
	// No instance token hash is ever written into a cell.
	for _, c := range []*Cell{f.alpha, f.bravo} {
		for _, tok := range []string{f.annTok, f.benTok} {
			var n int
			if err := c.side.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM credentials WHERE token_hash = ?`, hashToken(tok)).Scan(&n); err != nil || n != 0 {
				t.Errorf("%s holds an instance token hash: %d %v", c.Slug, n, err)
			}
		}
	}
}

// TestRouting: root is the default community, /c/<slug>/ is a community,
// and the refusals are uniform.
func TestRouting(t *testing.T) {
	f := newFixture(t)
	bravoOnly, bravoTok := f.issue(f.ben, f.bravo.ID)
	_ = bravoOnly
	if err := f.inst.RegisterCommunity(f.ctx, "c-charlie", "charlie", false); err != nil {
		t.Fatal(err)
	}
	if err := f.inst.SetCommunityState(f.ctx, "c-charlie", "suspended"); err != nil {
		t.Fatal(err)
	}
	f.link(f.ben, f.bravo, f.benB) // relink: harmless, same principal

	t.Run("root is the default community", func(t *testing.T) {
		if p := f.whoami("/v1/whoami", f.annTok); p.Name != "ann" || p.ID != f.annA {
			t.Errorf("root whoami = %+v", p)
		}
		a := f.do("GET", "/healthz", "", nil)
		if a.code != 200 || a.header.Get(CommunityHeader) != f.alpha.ID {
			t.Errorf("root healthz = %d %q", a.code, a.header.Get(CommunityHeader))
		}
	})
	t.Run("every forwarded answer names its community", func(t *testing.T) {
		a := f.do("GET", "/c/bravo/v1/whoami", f.benTok, nil)
		if a.header.Get(CommunityHeader) != f.bravo.ID {
			t.Errorf("Conch-Community = %q", a.header.Get(CommunityHeader))
		}
	})
	t.Run("a client cannot pick the community by header", func(t *testing.T) {
		req := "/v1/whoami"
		a := f.doHeader("GET", req, f.benTok, CommunityHeader, f.bravo.ID)
		if a.code != 404 {
			t.Errorf("root whoami as ben with header = %d", a.code)
		}
	})

	unauth := f.do("GET", "/c/alpha/v1/whoami", "", nil)
	notFound := f.do("GET", "/c/nope/v1/whoami", f.annTok, nil)
	uniform := []struct {
		name, path, tok string
		like            answer
	}{
		{"no bearer, known community", "/c/alpha/v1/whoami", "", unauth},
		{"no bearer, unknown community", "/c/nope/v1/whoami", "", unauth},
		{"no bearer, exempt route under /c/", "/c/alpha/healthz", "", unauth},
		{"no bearer, join under /c/", "/c/alpha/v1/join", "", unauth},
		{"bad bearer, known community", "/c/alpha/v1/whoami", "conch_" + strings.Repeat("A", 43), unauth},
		{"unknown community", "/c/nope/v1/whoami", f.benTok, notFound},
		{"suspended community", "/c/charlie/v1/whoami", f.benTok, notFound},
		{"non-member", "/c/alpha/v1/whoami", f.benTok, notFound},
		{"non-member at the root", "/v1/whoami", f.benTok, notFound},
		{"bravo-audience credential under alpha", "/c/alpha/v1/whoami", bravoTok, notFound},
	}
	for _, tc := range uniform {
		t.Run("uniform: "+tc.name, func(t *testing.T) {
			a := f.do("GET", tc.path, tc.tok, nil)
			if a.code != tc.like.code || !bytes.Equal(a.body, tc.like.body) {
				t.Errorf("= %d %s, want %d %s", a.code, a.body, tc.like.code, tc.like.body)
			}
			if a.header.Get(CommunityHeader) != "" {
				t.Errorf("a refusal names a community: %q", a.header.Get(CommunityHeader))
			}
		})
	}
	t.Run("bravo-audience credential works in bravo", func(t *testing.T) {
		if p := f.whoami("/c/bravo/v1/whoami", bravoTok); p.Name != "ben" {
			t.Errorf("= %+v", p)
		}
	})
	t.Run("a link the cell does not confirm is no link", func(t *testing.T) {
		ref, _ := newRef()
		if err := f.bravo.SetLinkRef(f.ctx, f.annB, ref); err != nil {
			t.Fatal(err)
		}
		a := f.do("GET", "/c/bravo/v1/whoami", f.annTok, nil)
		if a.code != notFound.code || !bytes.Equal(a.body, notFound.body) {
			t.Errorf("one-sided link = %d %s", a.code, a.body)
		}
	})
}

func (f *fixture) doHeader(method, path, tok, k, v string) answer {
	f.t.Helper()
	req, _ := http.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set(k, v)
	rec := newRecorder()
	f.rt.ServeHTTP(rec, req)
	return answer{rec.Code, rec.Body.Bytes(), rec.Header()}
}

// TestCommunityAudienceRefusedOnEveryInstanceRoute walks the whole instance
// route table.
func TestCommunityAudienceRefusedOnEveryInstanceRoute(t *testing.T) {
	f := newFixture(t)
	_, communityTok := f.issue(f.ben, f.bravo.ID)
	// A legacy credential moved at enable has the default community as its
	// audience; it is refused the same way.
	_, legacyTok := f.issue(f.ann, f.alpha.ID)
	for _, ir := range instanceRoutes {
		path := strings.NewReplacer("{code}", "abc123", "{token}", "hook123").Replace(ir.pattern)
		t.Run(ir.method+" "+ir.pattern, func(t *testing.T) {
			none := f.do(ir.method, path, "", nil)
			for name, tok := range map[string]string{"community": communityTok, "legacy": legacyTok} {
				a := f.do(ir.method, path, tok, nil)
				if a.code != none.code || !bytes.Equal(a.body, none.body) {
					t.Errorf("%s credential = %d %s; no credential = %d %s", name, a.code, a.body, none.code, none.body)
				}
				if !ir.bearerless && a.code != http.StatusUnauthorized {
					t.Errorf("%s credential = %d, want 401", name, a.code)
				}
			}
			if !ir.bearerless && ir.method == http.MethodGet {
				if a := f.do(ir.method, path, f.benTok, nil); a.code == http.StatusUnauthorized {
					t.Errorf("instance credential refused: %d", a.code)
				}
			}
		})
	}
	// Sanity: the community credential is live where it belongs.
	if p := f.whoami("/c/bravo/v1/whoami", communityTok); p.Name != "ben" {
		t.Errorf("community credential in bravo = %+v", p)
	}
	if a := f.do("GET", "/v1/instance/nope", f.benTok, nil); a.code != 404 {
		t.Errorf("unknown instance route = %d", a.code)
	}
}

// TestShadowTerminal: a revoked shadow is terminal for its pair, whatever
// revoked it, and whatever the cell file later says.
func TestShadowTerminal(t *testing.T) {
	t.Run("sign out of one community", func(t *testing.T) {
		f := newFixture(t)
		f.whoami("/c/bravo/v1/whoami", f.annTok)
		if a := f.do("DELETE", "/c/bravo/v1/credentials/current", f.annTok, nil); a.code != 204 {
			t.Fatalf("sign out of bravo = %d %s", a.code, a.body)
		}
		if a := f.do("GET", "/c/bravo/v1/whoami", f.annTok, nil); a.code != 401 {
			t.Errorf("bravo after sign-out = %d", a.code)
		}
		f.whoami("/c/alpha/v1/whoami", f.annTok)
		if n := f.countShadows(f.bravo, f.annCred.ID); n != 1 {
			t.Errorf("shadows of ann in bravo = %d, want 1 (never re-minted)", n)
		}
		// A restore that predates the shadow: the cell forgets it entirely.
		sh := f.shadowOf(f.bravo, f.annCred.ID)
		if _, err := f.bravo.side.ExecContext(f.ctx, `DELETE FROM instance_credential_ref WHERE shadow_credential_id = ?`, sh.ID); err != nil {
			t.Fatal(err)
		}
		if a := f.do("GET", "/c/bravo/v1/whoami", f.annTok, nil); a.code != 401 {
			t.Errorf("bravo after the cell forgot the shadow = %d, want 401", a.code)
		}
		if n := f.countShadows(f.bravo, f.annCred.ID); n != 0 {
			t.Errorf("router re-minted a terminal pair: %d", n)
		}
	})
	t.Run("revoked inside the cell", func(t *testing.T) {
		f := newFixture(t)
		f.whoami("/c/alpha/v1/whoami", f.annTok)
		sh := f.shadowOf(f.alpha, f.annCred.ID)
		// An operator's DELETE /v1/credentials/{id} in alpha, or a role
		// change revocation: the cell acts alone.
		if err := f.alpha.Store.RevokeCredential(f.ctx, "system", sh.ID); err != nil {
			t.Fatal(err)
		}
		if a := f.do("GET", "/c/alpha/v1/whoami", f.annTok, nil); a.code != 401 {
			t.Errorf("after cell revoke = %d", a.code)
		}
		if term, _ := f.inst.ShadowRevoked(f.ctx, f.annCred.ID, f.alpha.ID); !term {
			t.Error("no SHADOW_REVOCATION written")
		}
		if n := f.countShadows(f.alpha, f.annCred.ID); n != 1 {
			t.Errorf("shadows = %d, want 1", n)
		}
		f.whoami("/c/bravo/v1/whoami", f.annTok)
	})
	t.Run("restore admits only credentials issued after it", func(t *testing.T) {
		f := newFixture(t)
		f.whoami("/c/bravo/v1/whoami", f.benTok)
		base := time.Now()
		f.inst.now = func() time.Time { return base.Add(time.Second) }
		if err := f.inst.MarkRestored(f.ctx, f.bravo.ID); err != nil {
			t.Fatal(err)
		}
		// The live shadow from before the restore is still in the file
		// (step 4 of the restore row has not run): refused anyway.
		if a := f.do("GET", "/c/bravo/v1/whoami", f.benTok, nil); a.code != 401 {
			t.Errorf("pre-restore credential = %d, want 401", a.code)
		}
		f.inst.now = func() time.Time { return base.Add(2 * time.Second) }
		_, fresh := f.issue(f.ben, audienceInstance)
		f.inst.now = time.Now
		if p := f.whoami("/c/bravo/v1/whoami", fresh); p.Name != "ben" {
			t.Errorf("fresh credential = %+v", p)
		}
	})
	t.Run("sign out everywhere", func(t *testing.T) {
		f := newFixture(t)
		f.whoami("/c/alpha/v1/whoami", f.annTok)
		f.whoami("/c/bravo/v1/whoami", f.annTok)
		if a := f.do("DELETE", "/v1/instance/me/sessions/current", f.annTok, nil); a.code != 204 {
			t.Fatalf("= %d %s", a.code, a.body)
		}
		for _, c := range []*Cell{f.alpha, f.bravo} {
			if a := f.do("GET", "/c/"+c.Slug+"/v1/whoami", f.annTok, nil); a.code != 401 {
				t.Errorf("%s = %d", c.Slug, a.code)
			}
			if sh := f.shadowOf(c, f.annCred.ID); !sh.Revoked {
				t.Errorf("%s shadow not revoked by the fan-out", c.Slug)
			}
		}
		f.whoami("/c/bravo/v1/whoami", f.benTok)
	})
}

// TestShadowSlice runs sessions and voice holders through approach (a) on
// the unmodified store and shows where the cell's own liveness lags the
// instance.
func TestShadowSlice(t *testing.T) {
	f := newFixture(t)
	a := f.do("POST", "/c/bravo/v1/sessions", f.benTok, schema.CreateSessionRequestV1{Client: "spike"})
	if a.code != 201 {
		t.Fatalf("create session = %d %s", a.code, a.body)
	}
	var sess schema.SessionV1
	if err := json.Unmarshal(a.body, &sess); err != nil {
		t.Fatal(err)
	}
	sh := f.shadowOf(f.bravo, f.benCred.ID)
	room, err := f.bravo.Store.ChannelVoiceRoom(f.ctx, f.generalB)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.bravo.Store.RecordVoiceHolder(f.ctx, room.ID, f.benB, sh.ID); err != nil {
		t.Fatal(err)
	}
	reg, err := f.bravo.Store.CreatePushRegistration(f.ctx, sh.ID, pushTarget("x"), time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// The instance revokes Ben's credential. The router refuses at once...
	if err := f.inst.RevokeCredential(f.ctx, f.benCred.ID); err != nil {
		t.Fatal(err)
	}
	if a := f.do("GET", "/c/bravo/v1/whoami", f.benTok, nil); a.code != 401 {
		t.Errorf("after instance revoke = %d", a.code)
	}
	// ...but the cell's background paths still see a live shadow until the
	// fan-out: the push sender would wake, the voice poller would renew.
	if live, _ := f.bravo.Store.PushRegistrationLive(f.ctx, reg.ID, time.Now()); !live {
		t.Error("expected the fan-out window: push still live in the cell")
	}
	if bad, _ := f.bravo.Store.VoiceRoomHasInvalidHolder(f.ctx, room.ID, time.Now()); bad {
		t.Error("expected the fan-out window: holder still valid in the cell")
	}
	if err := f.rt.Repair(f.ctx); err != nil {
		t.Fatal(err)
	}
	if live, _ := f.bravo.Store.PushRegistrationLive(f.ctx, reg.ID, time.Now()); live {
		t.Error("push live after the fan-out")
	}
	if bad, _ := f.bravo.Store.VoiceRoomHasInvalidHolder(f.ctx, room.ID, time.Now()); !bad {
		t.Error("holder valid after the fan-out")
	}
	var ended *int64
	if err := f.bravo.side.QueryRowContext(f.ctx, `SELECT ended_at FROM sessions WHERE id = ?`, sess.ID).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if ended == nil {
		t.Error("session not ended with its shadow")
	}
}

// TestOwnerProtection compares the last-owner guard under both approaches.
func TestOwnerProtection(t *testing.T) {
	f := newFixture(t)
	// Both alpha principals are owners (set directly: test setup).
	if _, err := f.alpha.side.ExecContext(f.ctx, `UPDATE principals SET role = 'operator', owner = 1 WHERE id IN (?, ?)`, f.annA, f.doraA); err != nil {
		t.Fatal(err)
	}
	// Ann has used alpha since the role change; Dora has a live link and a
	// live instance credential but has not been to alpha, so she has no
	// shadow.
	f.whoami("/c/alpha/v1/whoami", f.annTok)

	t.Run("(a) unmodified guard undercounts an owner with no shadow", func(t *testing.T) {
		_, err := f.alpha.Store.DisablePrincipal(f.ctx, "system", f.annA)
		if err == nil {
			t.Fatal("disable of ann allowed; expected the guard to miss dora")
		}
		if !strings.Contains(err.Error(), store.ErrLastOperator.Error()) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("(a) the last owner's shadow cannot be revoked by today's path", func(t *testing.T) {
		sh := f.shadowOf(f.alpha, f.annCred.ID)
		err := f.alpha.Store.RevokeCredential(f.ctx, "system", sh.ID)
		if err == nil || !strings.Contains(err.Error(), store.ErrLastOperator.Error()) {
			t.Fatalf("revoke = %v, want ErrLastOperator", err)
		}
		// RevokeShadow, the fan-out's path, must not be stopped by it.
		if err := f.alpha.RevokeShadow(f.ctx, sh.ID); err != nil {
			t.Fatal(err)
		}
		if sh := f.shadowOf(f.alpha, f.annCred.ID); !sh.Revoked {
			t.Fatal("fan-out could not revoke the owner's shadow")
		}
	})
	t.Run("(b) rewritten guard counts by link and instance credential", func(t *testing.T) {
		rw, err := NewRewrite(f.ctx, f.alpha, f.inst)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rw.Close() }()
		n, err := rw.OwnersAbleToSignIn(f.ctx, f.annA)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("owners other than ann = %d, want 1 (dora)", n)
		}
	})
}

// TestRewriteSlice runs approach (b) on the slice: instance ids stored
// directly in the cell, liveness from instance.db.
func TestRewriteSlice(t *testing.T) {
	f := newFixture(t)
	rw, err := NewRewrite(f.ctx, f.bravo, f.inst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rw.Close() }()
	sid, err := rw.CreateSession(f.ctx, f.benCred.ID, f.benB, "spike", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := rw.CreatePushRegistration(f.ctx, f.benCred.ID, f.benB, "org.spike.app", "https://push.invalid/b")
	if err != nil {
		t.Fatal(err)
	}
	room, err := f.bravo.Store.ChannelVoiceRoom(f.ctx, f.generalB)
	if err != nil {
		t.Fatal(err)
	}
	if err := rw.RecordVoiceHolder(f.ctx, room.ID, f.benB, f.benCred.ID); err != nil {
		t.Fatal(err)
	}
	// Ann's instance credential cannot act as Ben.
	if _, err := rw.CreateSession(f.ctx, f.annCred.ID, f.benB, "spike", nil); err == nil {
		t.Error("ann's credential made a session for ben")
	}
	// Today's unrewritten paths see the rows as foreign: no credentials row.
	if live, _ := f.bravo.Store.PushRegistrationLive(f.ctx, pid, time.Now()); live {
		t.Error("unrewritten push liveness accepted an instance id")
	}

	// So does today's voice check: its LEFT JOIN finds no credentials row
	// and calls the live holder revoked, so the poller would rotate a live
	// person's room on every pass. Unrewritten paths fail closed here, at
	// the cost of availability.
	if bad, err := f.bravo.Store.VoiceRoomHasInvalidHolder(f.ctx, room.ID, time.Now()); err != nil || !bad {
		t.Errorf("unrewritten voice check = %v, %v; want a (false) violation", bad, err)
	}
	if bad, _ := rw.RoomHasInvalidHolder(f.ctx, room.ID); bad {
		t.Error("rewritten voice check refused a live holder")
	}
	if live, _ := rw.PushRegistrationLive(f.ctx, pid); !live {
		t.Error("rewritten push liveness refused a live credential")
	}
	// Revocation needs no fan-out under (b): the next question is answered
	// by the instance.
	if err := f.inst.RevokeCredential(f.ctx, f.benCred.ID); err != nil {
		t.Fatal(err)
	}
	if live, _ := rw.PushRegistrationLive(f.ctx, pid); live {
		t.Error("push live after instance revoke")
	}
	if bad, _ := rw.RoomHasInvalidHolder(f.ctx, room.ID); !bad {
		t.Error("holder valid after instance revoke")
	}
	if n, err := rw.SweepDeadSessions(f.ctx); err != nil || n != 1 {
		t.Errorf("sweep ended %d, %v; want 1", n, err)
	}
	if live, _ := rw.SessionLive(f.ctx, sid); live {
		t.Error("session live after sweep")
	}
}

// TestRewriteCheckThenWriteGap: under (b) the credential check and the
// community write are in different databases, so a revoke can land between
// them. Today they share one transaction.
func TestRewriteCheckThenWriteGap(t *testing.T) {
	f := newFixture(t)
	rw, err := NewRewrite(f.ctx, f.bravo, f.inst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rw.Close() }()
	sid, err := rw.CreateSession(f.ctx, f.benCred.ID, f.benB, "spike", func() {
		if err := f.inst.RevokeCredential(f.ctx, f.benCred.ID); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if live, _ := rw.SessionLive(f.ctx, sid); !live {
		t.Fatal("expected the gap: a session for a credential revoked before the insert")
	}
	if n, _ := rw.SweepDeadSessions(f.ctx); n != 1 {
		t.Errorf("sweep ended %d, want 1", n)
	}
}

// TestRewriteIDDomainHazard: under (b) a cell table can hold ids from two
// domains during the migration, and an unrewritten path takes an instance
// id for a cell id. With colliding ids that is another person's credential.
func TestRewriteIDDomainHazard(t *testing.T) {
	f := newFixture(t)
	f.whoami("/c/bravo/v1/whoami", f.benTok) // ben's shadow: cell credential 1
	if f.annCred.ID != f.shadowOf(f.bravo, f.benCred.ID).ID {
		t.Skip("ids did not collide")
	}
	// An unrewritten path handed Ann's instance credential id.
	reg, err := f.bravo.Store.CreatePushRegistration(f.ctx, f.annCred.ID, pushTarget("hazard"), time.Now())
	if err != nil {
		t.Fatalf("expected the hazard to succeed silently, got %v", err)
	}
	var principal int64
	if err := f.bravo.side.QueryRowContext(f.ctx, `SELECT principal_id FROM push_registrations WHERE id = ?`, reg.ID).Scan(&principal); err != nil {
		t.Fatal(err)
	}
	if principal != f.benB {
		t.Fatalf("principal = %d", principal)
	}
	t.Logf("ann's instance credential id %d registered push for ben (bravo principal %d): wrong person, no error", f.annCred.ID, principal)
}

// TestSoleOwnerSignsOutOfCommunity: the cell's last-owner guard refuses to
// revoke the sole owner's shadow, because in the cell the owner holds no
// password. The router wrote the terminal record first, so access is gone
// anyway; the answer and the state disagree until the repair pass.
func TestSoleOwnerSignsOutOfCommunity(t *testing.T) {
	f := newFixture(t)
	if _, err := f.alpha.side.ExecContext(f.ctx, `UPDATE principals SET role = 'operator', owner = 1 WHERE id = ?`, f.annA); err != nil {
		t.Fatal(err)
	}
	f.whoami("/c/alpha/v1/whoami", f.annTok)
	a := f.do("DELETE", "/c/alpha/v1/credentials/current", f.annTok, nil)
	if a.code == http.StatusNoContent {
		t.Fatalf("expected the cell to refuse the sole owner's sign-out, got 204")
	}
	t.Logf("cell answered the sole owner's sign-out with %d %s", a.code, bytes.TrimSpace(a.body))
	if a := f.do("GET", "/c/alpha/v1/whoami", f.annTok, nil); a.code != http.StatusUnauthorized {
		t.Errorf("after the refused sign-out = %d, want 401 (terminal record written first)", a.code)
	}
	if sh := f.shadowOf(f.alpha, f.annCred.ID); sh.Revoked {
		t.Error("shadow already revoked; expected the cell to have refused")
	}
	if err := f.rt.Repair(f.ctx); err != nil {
		t.Fatal(err)
	}
	if sh := f.shadowOf(f.alpha, f.annCred.ID); !sh.Revoked {
		t.Error("repair did not revoke the shadow")
	}
	f.whoami("/c/bravo/v1/whoami", f.annTok)
}
