package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/njdaniel/conch/internal/server/avatar"
	"github.com/njdaniel/conch/internal/server/avatar/avatartest"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Avatars over REST (issue #2596, docs/design/avatars.md §3.2–§3.8). Every
// picture is made here, with the stdlib encoders and hand-written metadata
// (avatartest): no binary fixture.

func avatarPath(id int64) string { return fmt.Sprintf("/v1/principals/%d/avatar", id) }

// avatarRequest sends body to the server with the headers given; a header
// "" is not set.
func avatarRequest(t *testing.T, srv *Server, method, path, token string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func putAvatar(t *testing.T, srv *Server, token string, id int64, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return avatarRequest(t, srv, http.MethodPut, avatarPath(id), token, bytes.NewReader(body), nil)
}

// picture is a small PNG that differs for each seed.
func picture(t *testing.T, seed int) []byte {
	t.Helper()
	return avatartest.PNG(t, avatartest.Fill(40, 30, func(x, y int) color.NRGBA {
		return color.NRGBA{uint8(x*6 + seed), uint8(y*8 + 3*seed), uint8(seed * 17), 255} // #nosec G115 -- a test pattern: wrapping mod 256 is intended
	}))
}

// setAvatar puts a picture for the person token belongs to and answers its
// hash.
func setAvatar(t *testing.T, srv *Server, token string, id int64, seed int) string {
	t.Helper()
	rec := putAvatar(t, srv, token, id, picture(t, seed))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT avatar of %d = %d %s", id, rec.Code, rec.Body)
	}
	return decodeBody[schema.PrincipalAvatarV1](t, rec).SHA256
}

func refusedRows(t *testing.T, f *authFixture, reason string) int {
	t.Helper()
	n := 0
	for _, e := range f.audit(t) {
		if e.Action == store.AuditAvatarSetRefused && e.Detail == "reason="+reason {
			n++
		}
	}
	return n
}

// PUT: who may set, and what is a picture (avatars.md §3.2).
func TestPutAvatar(t *testing.T) {
	gradient := func(x, y int) color.NRGBA { return color.NRGBA{uint8(x), uint8(y), uint8(x ^ y), 255} } // #nosec G115 -- a test pattern: wrapping mod 256 is intended
	jpegBytes := avatartest.JPEG(t, avatartest.Fill(300, 200, gradient))
	pngBytes := avatartest.PNG(t, avatartest.Fill(300, 200, gradient))
	tests := []struct {
		name        string
		caller      string // root, alice, bot, guest, or "" for none
		target      string // the same, or "ghost"
		body        []byte
		contentType string
		status      int
		code        string
		denied      bool   // an access_denied row
		refused     string // the avatar_set_refused reason, if one
	}{
		{name: "a person sets their own PNG", caller: "alice", target: "alice", body: pngBytes, status: 200},
		{name: "a JPEG sent as image/png passes: the bytes rule", caller: "alice", target: "alice", body: jpegBytes, contentType: "image/png", status: 200},
		{name: "a PNG sent as text/html passes", caller: "alice", target: "alice", body: pngBytes, contentType: "text/html", status: 200},
		{name: "the operator sets its own", caller: "root", target: "root", body: pngBytes, status: 200},
		{name: "a member sets the operator's", caller: "alice", target: "root", body: pngBytes, status: 403, code: "forbidden", denied: true},
		{name: "a member probes an id nobody has", caller: "alice", target: "ghost", body: pngBytes, status: 403, code: "forbidden", denied: true},
		{name: "the operator sets a member's", caller: "root", target: "alice", body: pngBytes, status: 403, code: "forbidden", denied: true},
		{name: "an agent sets its own", caller: "bot", target: "bot", body: pngBytes, status: 403, code: schema.ErrorCodeAgentsNoAvatar, denied: true},
		{name: "a guest sets its own", caller: "guest", target: "guest", body: pngBytes, status: 403, code: schema.ErrorCodeGuestNotAllowed, denied: true},
		{name: "no credential", caller: "", target: "alice", body: pngBytes, status: 401, code: "unauthenticated"},
		{name: "an SVG", caller: "alice", target: "alice", body: avatartest.SVG(), contentType: "image/svg+xml", status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "a GIF", caller: "alice", target: "alice", body: avatartest.GIF(), contentType: "image/gif", status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "a WebP", caller: "alice", target: "alice", body: avatartest.WebP(), contentType: "image/webp", status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "HTML sent as image/png", caller: "alice", target: "alice", body: avatartest.HTML(), contentType: "image/png", status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "an empty body", caller: "alice", target: "alice", body: nil, status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "a 20000 by 20000 header", caller: "alice", target: "alice", body: avatartest.PNGHeader(20000, 20000), status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "4000 by 3001: over 12 million pixels", caller: "alice", target: "alice", body: avatartest.PNGHeader(4000, 3001), status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "a truncated PNG", caller: "alice", target: "alice", body: pngBytes[:len(pngBytes)/2], status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "a truncated JPEG", caller: "alice", target: "alice", body: jpegBytes[:len(jpegBytes)/2], status: 400, code: schema.ErrorCodeAvatarInvalid, refused: "invalid"},
		{name: "a body over 2 MiB", caller: "alice", target: "alice", body: append(append([]byte{}, pngBytes...), make([]byte, schema.MaxAvatarUploadBytes)...), status: 413, code: "file_too_large", refused: "too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			general, err := f.srv.store.ChannelByName(context.Background(), "general")
			if err != nil {
				t.Fatal(err)
			}
			g := newGuest(t, f.srv, "", time.Hour, time.Hour, general.ID)
			tokens := map[string]string{"root": f.rootTok, "alice": f.aliceTok, "bot": f.botTok, "guest": g.Token, "": ""}
			ids := map[string]int64{"root": f.root.ID, "alice": f.alice.ID, "bot": f.bot.ID, "guest": g.Principal.ID, "ghost": 987654}
			hdr := map[string]string{}
			if tt.contentType != "" {
				hdr["Content-Type"] = tt.contentType
			}
			denied := countAction(f.audit(t), "access_denied")
			start := time.Now()
			rec := avatarRequest(t, f.srv, http.MethodPut, avatarPath(ids[tt.target]), tokens[tt.caller], bytes.NewReader(tt.body), hdr)
			took := time.Since(start)
			if tt.status != http.StatusOK {
				assertErrorBody(t, rec, tt.status, tt.code)
			} else {
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d %s", rec.Code, rec.Body)
				}
				got := decodeBody[schema.PrincipalAvatarV1](t, rec)
				if err := got.Validate(); err != nil {
					t.Fatalf("the answer is not a valid PrincipalAvatarV1: %v (%+v)", err, got)
				}
				if got.PrincipalID != ids[tt.target] || got.MediaType != schema.AvatarMediaType || got.Width > schema.AvatarSize || got.Height > schema.AvatarSize || got.Width != got.Height {
					t.Errorf("answer = %+v", got)
				}
				// The hash is the hash of the bytes GET serves.
				get := f.do(t, http.MethodGet, avatarPath(ids[tt.target]), tokens[tt.caller], "")
				if get.Code != http.StatusOK {
					t.Fatalf("GET = %d %s", get.Code, get.Body)
				}
				sum := sha256.Sum256(get.Body.Bytes())
				if hex.EncodeToString(sum[:]) != got.SHA256 || int64(get.Body.Len()) != got.Size {
					t.Errorf("GET served %d bytes hashing %x; the PUT said %d and %s", get.Body.Len(), sum, got.Size, got.SHA256)
				}
				if bytes.Equal(get.Body.Bytes(), tt.body) {
					t.Error("the stored bytes are the uploaded bytes: nothing was re-encoded")
				}
			}
			if after := countAction(f.audit(t), "access_denied"); (after > denied) != tt.denied {
				t.Errorf("access_denied rows %d -> %d; want a new one: %v", denied, after, tt.denied)
			}
			for _, reason := range []string{"invalid", "too_large", "busy"} {
				want := 0
				if reason == tt.refused {
					want = 1
				}
				if n := refusedRows(t, f, reason); n != want {
					t.Errorf("%d avatar_set_refused reason=%s rows, want %d", n, reason, want)
				}
			}
			if tt.status == http.StatusRequestEntityTooLarge && rec.Header().Get("Connection") != "close" {
				t.Errorf("Connection = %q, want close", rec.Header().Get("Connection"))
			}
			if strings.Contains(tt.name, "20000") && took > 100*time.Millisecond {
				t.Errorf("the bomb's header took %s to refuse", took)
			}
		})
	}
}

// A body over the cap with no declared length is cut off while it is read.
func TestPutAvatarUnannouncedOversize(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	body := io.MultiReader(bytes.NewReader(picture(t, 1)), bytes.NewReader(make([]byte, schema.MaxAvatarUploadBytes)))
	rec := avatarRequest(t, f.srv, http.MethodPut, avatarPath(f.alice.ID), f.aliceTok, body, nil)
	assertErrorBody(t, rec, http.StatusRequestEntityTooLarge, "file_too_large")
	if rec.Header().Get("Connection") != "close" {
		t.Errorf("Connection = %q, want close", rec.Header().Get("Connection"))
	}
	if n := refusedRows(t, f, "too_large"); n != 1 {
		t.Errorf("%d too_large rows, want 1", n)
	}
}

// storedPNG is what GET serves of principal id, to its owner.
func storedPNG(t *testing.T, f *authFixture, token string, id int64) []byte {
	t.Helper()
	rec := f.do(t, http.MethodGet, avatarPath(id), token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

// What is stored (avatars.md §3.3): metadata stripped, sizes, crop,
// transparency and orientation, through the route.
func TestAvatarStoredRendition(t *testing.T) {
	gps := avatartest.EXIF(1, true, true)
	pic := avatartest.Fill(64, 48, func(x, y int) color.NRGBA { return color.NRGBA{uint8(x * 4), uint8(y * 5), 128, 255} }) // #nosec G115 -- a test pattern: wrapping mod 256 is intended
	green := color.NRGBA{0, 255, 0, 255}
	photo := avatartest.Fill(4000, 3000, func(x, _ int) color.NRGBA {
		if x < 500 || x >= 3500 {
			return color.NRGBA{255, 0, 0, 255}
		}
		return green
	})
	tests := []struct {
		name  string
		body  []byte
		side  int
		check func(t *testing.T, png []byte)
	}{
		{name: "a PNG with eXIf (GPS), tEXt and an ICC profile", side: 48,
			body: avatartest.WithPNGChunks(t, avatartest.PNG(t, pic), avatartest.EXIfChunk(gps), avatartest.TEXt("Comment", "at home"), avatartest.ICCP())},
		{name: "a JPEG with EXIF (GPS), a comment and an ICC profile", side: 48,
			body: avatartest.WithJPEGSegments(t, avatartest.JPEG(t, pic), avatartest.APP1EXIF(gps), avatartest.COM("at home"), avatartest.APP2ICC())},
		{name: "a 4000 by 3000 JPEG", side: 256, body: avatartest.JPEG(t, photo), check: func(t *testing.T, p []byte) {
			if !allNear(t, p, green) {
				t.Error("the 4000 by 3000 photo was not centre-cropped")
			}
		}},
		{name: "a 100 by 100 PNG", side: 100, body: avatartest.PNG(t, avatartest.Fill(100, 100, avatartest.Solid(green)))},
		{name: "a transparent PNG", side: 32, body: avatartest.PNG(t, avatartest.Fill(32, 32, avatartest.Solid(color.NRGBA{}))), check: func(t *testing.T, p []byte) {
			if !allNear(t, p, color.NRGBA{}) {
				t.Error("a transparent source did not stay transparent")
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			rec := putAvatar(t, f.srv, f.aliceTok, f.alice.ID, tt.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
			}
			got := decodeBody[schema.PrincipalAvatarV1](t, rec)
			if got.Width != tt.side || got.Height != tt.side {
				t.Errorf("stored %dx%d, want %d square", got.Width, got.Height, tt.side)
			}
			stored := storedPNG(t, f, f.aliceTok, f.alice.ID)
			types := avatartest.ChunkTypes(t, stored)
			if err := checkAvatarChunks(types); err != nil {
				t.Error(err)
			}
			for _, leak := range []string{"at home", "Exif", "ICC_PROFILE"} {
				if bytes.Contains(stored, []byte(leak)) {
					t.Errorf("the stored PNG holds %q", leak)
				}
			}
			if tt.check != nil {
				tt.check(t, stored)
			}
		})
	}
	// Each EXIF orientation, through the route, gives the reference's
	// pixels: one person each, so the limits stay out of it.
	ref := avatartest.Fill(96, 64, func(x, y int) color.NRGBA {
		switch {
		case x < 48 && y < 32:
			return color.NRGBA{255, 0, 0, 255}
		case y < 32:
			return color.NRGBA{0, 255, 0, 255}
		case x < 48:
			return color.NRGBA{0, 0, 255, 255}
		}
		return color.NRGBA{255, 255, 255, 255}
	})
	f := newAuthFixture(t, AuthRequired)
	refPNG := storedFor(t, f, "ref", avatartest.PNG(t, ref))
	for o := 1; o <= 8; o++ {
		data := avatartest.WithJPEGSegments(t, avatartest.JPEG(t, avatartest.Stored(ref, o)), avatartest.APP1EXIF(avatartest.EXIF(uint16(o), true, o%2 == 0)))
		got := storedFor(t, f, fmt.Sprintf("orient-%d", o), data)
		for _, p := range [][2]int{{16, 16}, {48, 16}, {16, 48}, {48, 48}} {
			if g, w := pixelAt(t, got, p[0], p[1]), pixelAt(t, refPNG, p[0], p[1]); !colorNear(g, w, 8) {
				t.Errorf("orientation %d: pixel %v = %v, want %v", o, p, g, w)
			}
		}
	}
}

// storedFor makes a person named name, sets data as their picture and
// answers the stored bytes.
func storedFor(t *testing.T, f *authFixture, name string, data []byte) []byte {
	t.Helper()
	ctx := context.Background()
	p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := f.srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putAvatar(t, f.srv, tok, p.ID, data); rec.Code != http.StatusOK {
		t.Fatalf("PUT for %s = %d %s", name, rec.Code, rec.Body)
	}
	return storedPNG(t, f, tok, p.ID)
}

// The other uploads' tests are in internal/server/avatar.
func TestRouteRefusesAnyDecoderButPNGAndJPEG(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	for _, body := range [][]byte{avatartest.GIF(), avatartest.WebP()} {
		assertErrorBody(t, putAvatar(t, f.srv, f.aliceTok, f.alice.ID, body), http.StatusBadRequest, schema.ErrorCodeAvatarInvalid)
	}
}

// Replace (avatars.md §3.7): the same picture is no change and no signal; a
// different one is avatar_set and both signals.
func TestAvatarReplaceSignals(t *testing.T) {
	f := newHideFixture(t)
	f.membersSee(t, false)
	people := map[string]store.Principal{"root": f.root, "zed": f.zed, "bob": f.bob, "carol": f.carol, "dave": f.dave, "agent": f.agentA}
	v := f.subscribe(people)
	v.owed()
	rosters := func() []string {
		var out []string
		for name, sub := range v {
			sub.hub.mu.Lock()
			if sub.roster {
				out = append(out, name)
			}
			sub.roster = false
			sub.hub.mu.Unlock()
		}
		slices.Sort(out)
		return out
	}
	rosters()
	sets := func() int { return countAction(f.audit(t), store.AuditAvatarSet) }

	first := setAvatar(t, f.srv, f.zedTok, f.zed.ID, 1)
	if n := sets(); n != 1 {
		t.Fatalf("%d avatar_set rows after the first set", n)
	}
	// zed's change is owed to whoever may know zed: the owner, zed, dave
	// (A); not bob (B), nor carol, zed's joiner, who does not know zed by
	// the link; never the agent.
	if got, want := v.owed(), []string{"dave", "root", "zed"}; !slices.Equal(got, want) {
		t.Errorf("the set owed the directory signal to %v, want %v", got, want)
	}
	if got := rosters(); len(got) != len(people) {
		t.Errorf("the set owed a roster to %v, want every socket", got)
	}
	again := setAvatar(t, f.srv, f.zedTok, f.zed.ID, 1)
	if again != first || sets() != 1 {
		t.Errorf("the same picture again: hash %s (was %s), %d avatar_set rows", again, first, sets())
	}
	if got := v.owed(); len(got) != 0 {
		t.Errorf("the same picture again owed the directory signal to %v", got)
	}
	if got := rosters(); len(got) != 0 {
		t.Errorf("the same picture again owed a roster to %v", got)
	}
	second := setAvatar(t, f.srv, f.zedTok, f.zed.ID, 2)
	if second == first || sets() != 2 {
		t.Errorf("another picture: hash %s, %d avatar_set rows", second, sets())
	}
	if got, want := v.owed(), []string{"dave", "root", "zed"}; !slices.Equal(got, want) {
		t.Errorf("another picture owed the directory signal to %v, want %v", got, want)
	}
	if got := rosters(); len(got) != len(people) {
		t.Errorf("another picture owed a roster to %v", got)
	}
	// A removal signals as a set does; removing nothing signals nothing.
	if rec := f.do(t, http.MethodDelete, avatarPath(f.zed.ID), f.zedTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	if got, want := v.owed(), []string{"dave", "root", "zed"}; !slices.Equal(got, want) {
		t.Errorf("the removal owed the directory signal to %v, want %v", got, want)
	}
	rosters()
	if rec := f.do(t, http.MethodDelete, avatarPath(f.zed.ID), f.zedTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE again = %d %s", rec.Code, rec.Body)
	}
	if got := v.owed(); len(got) != 0 {
		t.Errorf("removing nothing owed the directory signal to %v", got)
	}
	if got := rosters(); len(got) != 0 {
		t.Errorf("removing nothing owed a roster to %v", got)
	}
}

// The members frame carries the hash: a set reaches a reader of the channel
// as a frame naming it, the same list REST answers.
func TestAvatarMembersFrame(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	base := wsTestServer(t, f.srv)
	conn := dialEvents(t, base, "/v1/events/ws?channel=general", f.rootTok)
	if first := conn.next(); first.schema != schema.SessionRosterSchemaV1 {
		t.Fatalf("first frame = %v", first)
	}
	sha := setAvatar(t, f.srv, f.aliceTok, f.alice.ID, 1)
	seen := conn.until("alice's picture", isMembers(func(d schema.ChannelMembersV1) bool {
		m, ok := listsMember(d, f.alice.ID)
		return ok && m.AvatarSHA256 == sha
	}))
	frame := seen[len(seen)-1].members
	for _, m := range frame.Members {
		if m.PrincipalID != f.alice.ID && m.AvatarSHA256 != "" {
			t.Errorf("member %d carries %q", m.PrincipalID, m.AvatarSHA256)
		}
	}
	if err := frame.Validate(); err != nil {
		t.Errorf("the frame is not valid: %v", err)
	}
}

// The four naming documents carry avatar_sha256 for a person with a picture
// and omit it otherwise; an agent row never carries it (avatars.md §3.4).
func TestAvatarOnNamingDocuments(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	ctx := context.Background()
	sha := setAvatar(t, f.srv, f.aliceTok, f.alice.ID, 1)
	// The agent cannot set one; a row written underneath must still not be
	// shown (the store's base set, not the route, decides).
	if _, err := f.srv.store.SetAvatar(ctx, f.bot.ID, store.AvatarRendition{SHA256: sha, Width: 1, Height: 1, Bytes: []byte{1}}, store.AvatarLimits{}, time.Now()); !errors.Is(err, store.ErrAvatarNotAllowed) {
		t.Fatalf("an agent's set through the store = %v", err)
	}
	general, err := f.srv.store.ChannelByName(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.InsertMessage(ctx, general.ID, f.alice.ID, "hi"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.InsertMessage(ctx, general.ID, f.bot.ID, "beep"); err != nil {
		t.Fatal(err)
	}
	want := func(id int64) string {
		if id == f.alice.ID {
			return sha
		}
		return ""
	}
	// whoami, for each.
	for name, tok := range map[string]string{"alice": f.aliceTok, "root": f.rootTok, "bot": f.botTok} {
		rec := f.do(t, http.MethodGet, "/v1/whoami", tok, "")
		who := decodeBody[schema.WhoAmIResponseV1](t, rec)
		if who.AvatarSHA256 != want(who.ID) {
			t.Errorf("whoami of %s carries %q", name, who.AvatarSHA256)
		}
		if want(who.ID) == "" && strings.Contains(rec.Body.String(), "avatar_sha256") {
			t.Errorf("whoami of %s names avatar_sha256 with none: %s", name, rec.Body)
		}
	}
	// The directory, the channel members and the authors, as root and alice.
	for _, tok := range []string{f.rootTok, f.aliceTok} {
		dir := decodeBody[schema.ServerMembersResponseV1](t, f.do(t, http.MethodGet, "/v1/directory/members", tok, ""))
		for _, m := range dir.Members {
			if m.AvatarSHA256 != want(m.ID) {
				t.Errorf("the directory's row %d carries %q", m.ID, m.AvatarSHA256)
			}
		}
		if err := dir.Validate(); err != nil {
			t.Errorf("the directory page: %v", err)
		}
		members := decodeBody[schema.ListChannelMembersResponseV1](t, f.do(t, http.MethodGet, "/v1/channels/general/members", tok, ""))
		for _, m := range members.Members {
			if m.AvatarSHA256 != want(m.PrincipalID) {
				t.Errorf("the member row %d carries %q", m.PrincipalID, m.AvatarSHA256)
			}
		}
		authors := decodeBody[schema.ChannelAuthorsResponseV1](t, f.do(t, http.MethodGet,
			fmt.Sprintf("/v1/channels/general/authors?ids=%d,%d", f.alice.ID, f.bot.ID), tok, ""))
		if len(authors.Authors) != 2 {
			t.Fatalf("authors = %+v", authors)
		}
		for _, a := range authors.Authors {
			if a.AvatarSHA256 != want(a.PrincipalID) {
				t.Errorf("the author row %d carries %q", a.PrincipalID, a.AvatarSHA256)
			}
			if err := a.Validate(); err != nil {
				t.Errorf("author %d: %v", a.PrincipalID, err)
			}
		}
	}
}

// DELETE (avatars.md §3.5): self, a holder of manage_members (audited as
// moderation, owner-protected), and nobody else; idempotent.
func TestDeleteAvatar(t *testing.T) {
	f := newRestrictedFixture(t, Config{AuthMode: AuthRequired})
	ctx := context.Background()
	setAvatar(t, f.srv, f.rootTok, f.root.ID, 1)
	setAvatar(t, f.srv, f.memberTok, f.member.ID, 2)
	setAvatar(t, f.srv, f.member2Tok, f.member2.ID, 3)
	removed := func() []store.AuditEvent {
		var out []store.AuditEvent
		for _, e := range f.audit(t) {
			if e.Action == store.AuditAvatarRemoved {
				out = append(out, e)
			}
		}
		return out
	}
	steps := []struct {
		name   string
		token  string
		target int64
		status int
		code   string
		perm   schema.Permission
		row    string // the new avatar_removed row's detail, "-" for none
	}{
		{"a member removes someone else's", f.memberTok, f.member2.ID, 403, "forbidden", "", "-"},
		{"a member probes an id nobody has", f.memberTok, 987654, 403, "forbidden", "", "-"},
		{"a non-owner operator removes the owner's", f.opTok, f.root.ID, 403, "forbidden", "", "-"},
		{"a person removes their own", f.memberTok, f.member.ID, 204, "", "", ""},
		{"and again: nothing to remove", f.memberTok, f.member.ID, 204, "", "", "-"},
		{"an operator removes a member's", f.opTok, f.member2.ID, 204, "", "", "moderation=true"},
		{"an operator on an agent", f.opTok, f.agent.ID, 404, "principal_not_found", "", "-"},
		{"an operator on an id nobody has", f.opTok, 987654, 404, "principal_not_found", "", "-"},
		{"an agent removes its own", f.agTok, f.agent.ID, 403, schema.ErrorCodeAgentsNoAvatar, "", "-"},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			before := len(removed())
			rec := f.do(t, http.MethodDelete, avatarPath(st.target), st.token, "")
			if st.status == http.StatusNoContent {
				if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
					t.Fatalf("status = %d %s", rec.Code, rec.Body)
				}
			} else {
				assertErrorBody(t, rec, st.status, st.code)
			}
			rows := removed()
			switch {
			case st.row == "-" && len(rows) != before:
				t.Errorf("a new avatar_removed row: %+v", rows[len(rows)-1])
			case st.row != "-" && (len(rows) != before+1 || rows[len(rows)-1].Detail != st.row):
				t.Errorf("avatar_removed rows = %+v, want one more with detail %q", rows, st.row)
			}
		})
	}
	// An operator without manage_members is told which permission it lacks,
	// and the store says the same under its own lock.
	setAvatar(t, f.srv, f.member2Tok, f.member2.ID, 4)
	f.withhold(t, schema.PermActAsMembers, schema.PermManageMembers)
	rec := f.do(t, http.MethodDelete, avatarPath(f.member2.ID), f.opTok, "")
	assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodePermissionDenied)
	if got := permissionOf(t, rec.Body.Bytes()); got != schema.PermManageMembers {
		t.Errorf("the refusal names %q", got)
	}
	if _, err := f.srv.store.RemoveAvatar(ctx, fmt.Sprintf("principal:%d", f.op.ID), f.op.ID, f.member2.ID, time.Now()); !errors.Is(err, store.ErrManageMembersRequired) {
		t.Errorf("the store's own check = %v, want ErrManageMembersRequired", err)
	}
	if rec := f.do(t, http.MethodGet, avatarPath(f.member2.ID), f.member2Tok, ""); rec.Code != http.StatusOK {
		t.Errorf("member-2's picture after the refusals: %d", rec.Code)
	}
	// The operator still removes its own.
	setAvatar(t, f.srv, f.opTok, f.op.ID, 5)
	if rec := f.do(t, http.MethodDelete, avatarPath(f.op.ID), f.opTok, ""); rec.Code != http.StatusNoContent {
		t.Errorf("an operator without manage_members removing its own = %d %s", rec.Code, rec.Body)
	}
}

// GET (avatars.md §3.5, §3.7): the headers, the cache answers, HEAD, and the
// one 404 for every refusal and absence.
func TestGetAvatar(t *testing.T) {
	f := newHideFixture(t)
	ctx := context.Background()
	sha := setAvatar(t, f.srv, f.zedTok, f.zed.ID, 1)
	setAvatar(t, f.srv, f.bobTok, f.bob.ID, 2)
	setAvatar(t, f.srv, f.daveTok, f.dave.ID, 3)
	// off and gone are in A with zed, with pictures, then disabled and hidden.
	mk := func(name string, seed int) store.Principal {
		p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := f.srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.srv.store.AddChannelMember(ctx, "system", f.chA.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		setAvatar(t, f.srv, tok, p.ID, seed)
		return p
	}
	off := mk("avatar-off", 4)
	gone := mk("avatar-gone", 5)
	if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/principals/%d/disable", off.ID), f.rootTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/principals/%d/hide", gone.ID), f.rootTok, ""); rec.Code != http.StatusOK {
		t.Fatalf("hide = %d %s", rec.Code, rec.Body)
	}
	get := func(token, path string, hdr map[string]string) *httptest.ResponseRecorder {
		return avatarRequest(t, f.srv, http.MethodGet, path, token, nil, hdr)
	}

	t.Run("the picture and its headers", func(t *testing.T) {
		rec := get(f.daveTok, avatarPath(f.zed.ID), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d %s", rec.Code, rec.Body)
		}
		h := rec.Header()
		for k, want := range map[string]string{
			"Content-Type": "image/png", "X-Content-Type-Options": "nosniff", "ETag": `"` + sha + `"`,
			"Cache-Control": "private, no-store", "Content-Length": fmt.Sprint(rec.Body.Len()),
			"Vary": "Authorization",
		} {
			if got := h.Get(k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		if h.Get("Content-Disposition") != "" {
			t.Errorf("Content-Disposition = %q", h.Get("Content-Disposition"))
		}
	})
	t.Run("Cache-Control follows ?v=", func(t *testing.T) {
		for _, c := range []struct {
			v, want string
		}{
			{sha, "private, max-age=604800, immutable"},
			{strings.Repeat("0", 64), "private, no-store"},
			{"junk", "private, no-store"},
		} {
			rec := get(f.daveTok, avatarPath(f.zed.ID)+"?v="+c.v, nil)
			if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != c.want {
				t.Errorf("?v=%s: %d, Cache-Control %q; want 200 and %q", c.v, rec.Code, rec.Header().Get("Cache-Control"), c.want)
			}
			// A stale ?v= is served the current bytes.
			if sum := sha256.Sum256(rec.Body.Bytes()); hex.EncodeToString(sum[:]) != sha {
				t.Errorf("?v=%s served bytes that are not the current picture", c.v)
			}
		}
	})
	t.Run("If-None-Match", func(t *testing.T) {
		for _, c := range []struct {
			header string
			want   int
		}{
			{`"` + sha + `"`, http.StatusNotModified},
			{`W/"` + sha + `"`, http.StatusNotModified},
			{`"abc", "` + sha + `"`, http.StatusNotModified},
			{"*", http.StatusNotModified},
			{`"` + strings.Repeat("0", 64) + `"`, http.StatusOK},
		} {
			rec := get(f.daveTok, avatarPath(f.zed.ID), map[string]string{"If-None-Match": c.header})
			if rec.Code != c.want {
				t.Errorf("If-None-Match %s = %d, want %d", c.header, rec.Code, c.want)
			}
			if c.want == http.StatusNotModified && (rec.Body.Len() != 0 || rec.Header().Get("ETag") == "" || rec.Header().Get("Vary") != "Authorization") {
				t.Errorf("a 304 with a body, or without an ETag or Vary: %q %v", rec.Body, rec.Header())
			}
		}
		// A 304 is only for a picture the caller may see: bob may not know
		// zed with the cell off.
		f.membersSee(t, false)
		defer f.membersSee(t, true)
		rec := get(f.bobTok, avatarPath(f.zed.ID), map[string]string{"If-None-Match": `"` + sha + `"`})
		assertErrorBody(t, rec, http.StatusNotFound, schema.ErrorCodeAvatarNotFound)
	})
	t.Run("HEAD", func(t *testing.T) {
		rec := avatarRequest(t, f.srv, http.MethodHead, avatarPath(f.zed.ID), f.daveTok, nil, nil)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("ETag") == "" {
			t.Errorf("HEAD = %d, %d bytes, %v", rec.Code, rec.Body.Len(), rec.Header())
		}
	})
	t.Run("an agent", func(t *testing.T) {
		_, agentTok, err := f.srv.store.CreateCredential(ctx, "system", f.agentA.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		assertErrorBody(t, get(agentTok, avatarPath(f.zed.ID), nil), http.StatusForbidden, schema.ErrorCodeAgentsNoAvatar)
	})
	t.Run("one 404 for every refusal and absence", func(t *testing.T) {
		f.membersSee(t, false)
		defer f.membersSee(t, true)
		ghost := get(f.zedTok, avatarPath(987654), nil)
		assertErrorBody(t, ghost, http.StatusNotFound, schema.ErrorCodeAvatarNotFound)
		for _, c := range []struct {
			name   string
			target int64
		}{
			{"disabled", off.ID},
			{"hidden", gone.ID},
			{"an agent", f.agentA.ID},
			{"no picture", f.carol.ID},
			{"a stranger with the cell off", f.bob.ID},
			{"a stranger, with a stale ?v=", f.bob.ID},
		} {
			path := avatarPath(c.target)
			if strings.Contains(c.name, "?v=") {
				path += "?v=" + sha
			}
			rec := get(f.zedTok, path, nil)
			if rec.Code != ghost.Code || !bytes.Equal(rec.Body.Bytes(), ghost.Body.Bytes()) {
				t.Errorf("%s: %d %q, the ghost's %d %q", c.name, rec.Code, rec.Body, ghost.Code, ghost.Body)
			}
			for _, k := range []string{"Content-Type", "ETag", "Cache-Control", "X-Content-Type-Options"} {
				if rec.Header().Get(k) != ghost.Header().Get(k) {
					t.Errorf("%s: %s = %q, the ghost's %q", c.name, k, rec.Header().Get(k), ghost.Header().Get(k))
				}
			}
		}
	})
}

// Visibility is the name's (avatars.md §3.6): with see_member_directory off
// for members, zed (in A only) fetches the owner's and her joiner's pictures
// and not bob's (B only); once bob has written in a channel zed is in, zed
// fetches bob's even after bob left it.
func TestAvatarVisibility(t *testing.T) {
	f := newHideFixture(t)
	ctx := context.Background()
	for _, p := range []struct {
		tok string
		id  int64
	}{{f.rootTok, f.root.ID}, {f.carolTok, f.carol.ID}, {f.bobTok, f.bob.ID}, {f.daveTok, f.dave.ID}} {
		setAvatar(t, f.srv, p.tok, p.id, int(p.id))
	}
	f.membersSee(t, false)
	status := func(tok string, id int64) int { return f.do(t, http.MethodGet, avatarPath(id), tok, "").Code }
	for _, c := range []struct {
		name   string
		target int64
		want   int
	}{
		{"the owner, in A", f.root.ID, 200},
		{"dave, in A", f.dave.ID, 200},
		{"carol, zed's joiner", f.carol.ID, 200},
		{"bob, in B only", f.bob.ID, 404},
	} {
		if got := status(f.zedTok, c.target); got != c.want {
			t.Errorf("zed fetches %s: %d, want %d", c.name, got, c.want)
		}
	}
	// Carol does not know zed by zed's link: the clause is one way.
	setAvatar(t, f.srv, f.zedTok, f.zed.ID, 9)
	if got := status(f.carolTok, f.zed.ID); got != 404 {
		t.Errorf("carol fetches zed's: %d, want 404", got)
	}
	// zed and bob in the public C: they know each other.
	for _, p := range []store.Principal{f.zed, f.bob} {
		if _, err := f.srv.store.PutChannelMember(ctx, "system", f.chC.ID, p.ID, 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := status(f.zedTok, f.bob.ID); got != 200 {
		t.Errorf("zed fetches bob's in a shared channel: %d", got)
	}
	leave := func() {
		t.Helper()
		if rec := f.do(t, http.MethodDelete, fmt.Sprintf("/v1/channels/hide-c/members/%d", f.bob.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("bob leaves C: %d %s", rec.Code, rec.Body)
		}
	}
	// bob leaves without writing: zed knows him no more.
	leave()
	if got := status(f.zedTok, f.bob.ID); got != 404 {
		t.Errorf("zed fetches bob's after bob left without writing: %d, want 404", got)
	}
	// bob comes back, writes, leaves: the authored clause.
	if _, err := f.srv.store.PutChannelMember(ctx, "system", f.chC.ID, f.bob.ID, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.InsertMessage(ctx, f.chC.ID, f.bob.ID, "a word in C"); err != nil {
		t.Fatal(err)
	}
	leave()
	if got := status(f.zedTok, f.bob.ID); got != 200 {
		t.Errorf("zed fetches bob's, an author of a message zed may read: %d, want 200", got)
	}
	// The authors route names bob to zed, and the picture follows the name.
	authors := decodeBody[schema.ChannelAuthorsResponseV1](t, f.do(t, http.MethodGet, fmt.Sprintf("/v1/channels/hide-c/authors?ids=%d", f.bob.ID), f.zedTok, ""))
	if len(authors.Authors) != 1 || authors.Authors[0].AvatarSHA256 == "" {
		t.Errorf("the authors route = %+v, want bob with his hash", authors.Authors)
	}
	// carol is in nothing: bob's message tells her nothing.
	if got := status(f.carolTok, f.bob.ID); got != 404 {
		t.Errorf("carol fetches bob's: %d, want 404", got)
	}
	// With the cell on, everyone with a picture.
	f.membersSee(t, true)
	if got := status(f.carolTok, f.bob.ID); got != 200 {
		t.Errorf("carol fetches bob's with the cell on: %d", got)
	}
}

// A hide drops the picture; a disable keeps it, and a re-enable brings it
// back (avatars.md §3.1).
func TestAvatarHideAndReenable(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	ctx := context.Background()
	ghost, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "pic-ghost")
	if err != nil {
		t.Fatal(err)
	}
	_, ghostTok, err := f.srv.store.CreateCredential(ctx, "system", ghost.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	setAvatar(t, f.srv, f.aliceTok, f.alice.ID, 1)
	setAvatar(t, f.srv, ghostTok, ghost.ID, 2)
	do := func(method, path string, want int) {
		t.Helper()
		rec := f.do(t, method, path, f.rootTok, "")
		if ok := rec.Code == want || (want == http.StatusOK && rec.Code == http.StatusNoContent); !ok {
			t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
		}
	}
	do(http.MethodPost, fmt.Sprintf("/v1/principals/%d/disable", f.alice.ID), http.StatusOK)
	do(http.MethodGet, avatarPath(f.alice.ID), http.StatusNotFound)
	do(http.MethodPost, fmt.Sprintf("/v1/principals/%d/enable", f.alice.ID), http.StatusOK)
	do(http.MethodGet, avatarPath(f.alice.ID), http.StatusOK)
	do(http.MethodPost, fmt.Sprintf("/v1/principals/%d/hide", ghost.ID), http.StatusOK)
	do(http.MethodGet, avatarPath(ghost.ID), http.StatusNotFound)
	if h, err := f.srv.store.AvatarHash(ctx, ghost.ID); err != nil || h != "" {
		t.Errorf("a hidden principal's hash = %q, %v", h, err)
	}
	do(http.MethodPost, fmt.Sprintf("/v1/principals/%d/enable", ghost.ID), http.StatusOK)
	do(http.MethodGet, avatarPath(ghost.ID), http.StatusNotFound)
}

// The limits (avatars.md §3.8): the 11th set in a day and the 31st attempt
// answer 429 with Retry-After, refused uploads count, and a restart does not
// reset the count.
func TestAvatarLimits(t *testing.T) {
	t.Run("sets", func(t *testing.T) {
		f := newAuthFixture(t, AuthRequired)
		for i := 1; i <= avatarSetsPerDay; i++ {
			setAvatar(t, f.srv, f.aliceTok, f.alice.ID, i)
		}
		rec := putAvatar(t, f.srv, f.aliceTok, f.alice.ID, picture(t, 99))
		assertLimited(t, rec)
		// Past the limit every upload is refused before it is read, the
		// current picture too: no decode is spent on a limited person.
		assertLimited(t, putAvatar(t, f.srv, f.aliceTok, f.alice.ID, picture(t, avatarSetsPerDay)))
		// A restart: a second server over the same database still refuses.
		assertLimited(t, putAvatar(t, restarted(t, f.srv), f.aliceTok, f.alice.ID, picture(t, 99)))
		// Others are not limited by alice's count.
		setAvatar(t, f.srv, f.rootTok, f.root.ID, 1)
	})
	t.Run("attempts", func(t *testing.T) {
		f := newAuthFixture(t, AuthRequired)
		for i := 0; i < avatarAttemptsPerDay-1; i++ {
			assertErrorBody(t, putAvatar(t, f.srv, f.aliceTok, f.alice.ID, avatartest.SVG()), http.StatusBadRequest, schema.ErrorCodeAvatarInvalid)
		}
		setAvatar(t, f.srv, f.aliceTok, f.alice.ID, 1) // the 30th
		if n := refusedRows(t, f, "invalid"); n != avatarAttemptsPerDay-1 {
			t.Errorf("%d avatar_set_refused rows, want %d", n, avatarAttemptsPerDay-1)
		}
		assertLimited(t, putAvatar(t, f.srv, f.aliceTok, f.alice.ID, picture(t, 2)))
		// A refusal past the limit is the 429, not a decode: it writes no
		// row of its own.
		assertLimited(t, putAvatar(t, f.srv, f.aliceTok, f.alice.ID, avatartest.SVG()))
		if n := refusedRows(t, f, "invalid"); n != avatarAttemptsPerDay-1 {
			t.Errorf("%d avatar_set_refused rows after the 429s, want %d", n, avatarAttemptsPerDay-1)
		}
		assertLimited(t, putAvatar(t, restarted(t, f.srv), f.aliceTok, f.alice.ID, picture(t, 2)))
	})
}

// restarted is a second server over srv's database file, as a restart
// would make.
func restarted(t *testing.T, srv *Server) *Server {
	t.Helper()
	path, ok := testDBPaths.Load(srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	st, err := store.Open(context.Background(), path.(string))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(Config{AuthMode: AuthRequired, DataDir: t.TempDir(), Listen: "127.0.0.1:0"}, st)
}

// assertLimited requires a 429 rate_limited with Retry-After.
func assertLimited(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	assertErrorBody(t, rec, http.StatusTooManyRequests, schema.ErrorCodeRateLimited)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("a 429 without Retry-After")
	}
	if e := decodeBody[schema.Error](t, rec); e.RetryAfterSeconds <= 0 {
		t.Errorf("retry_after_seconds = %d", e.RetryAfterSeconds)
	}
}

// The decode slot (avatars.md §3.2 step 6, and the security review of
// #2596): one decode at a time; an upload waits for it at most
// avatarSlotWait, or until its client goes, and is then refused 503
// avatar_busy with Retry-After. A counted attempt is audited busy. The
// body is read and inspected before the slot is asked for, so a refusal
// of the content does not wait.
func TestAvatarBusy(t *testing.T) {
	if avatarDecodeSlots != 1 || avatarSlotWait != 5*time.Second {
		t.Fatalf("%d slots, a wait of %s; want 1 and 5s", avatarDecodeSlots, avatarSlotWait)
	}
	busy := func(t *testing.T, f *authFixture, rec *httptest.ResponseRecorder, rows int) {
		t.Helper()
		assertErrorBody(t, rec, http.StatusServiceUnavailable, schema.ErrorCodeAvatarBusy)
		if rec.Header().Get("Retry-After") != "2" {
			t.Errorf("Retry-After = %q, want 2", rec.Header().Get("Retry-After"))
		}
		if e := decodeBody[schema.Error](t, rec); e.RetryAfterSeconds != 2 {
			t.Errorf("retry_after_seconds = %d, want 2", e.RetryAfterSeconds)
		}
		if n := refusedRows(t, f, "busy"); n != rows {
			t.Errorf("%d busy rows, want %d", n, rows)
		}
	}
	f := newAuthFixture(t, AuthRequired)
	if cap(f.srv.avatarSlots) != 1 || f.srv.avatarSlotWait != avatarSlotWait {
		t.Fatalf("the server decodes %d at once and waits %s", cap(f.srv.avatarSlots), f.srv.avatarSlotWait)
	}
	f.srv.avatarSlotWait = 100 * time.Millisecond
	f.srv.avatarSlots <- struct{}{}

	t.Run("the wait is bounded", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			slots := f.srv.avatarSlots
			defer func() { f.srv.avatarSlots = slots }()
			f.srv.avatarSlots = make(chan struct{}, avatarDecodeSlots)
			f.srv.avatarSlots <- struct{}{}
			start := time.Now()
			rec := putAvatar(t, f.srv, f.aliceTok, f.alice.ID, picture(t, 1))
			if took := time.Since(start); took != f.srv.avatarSlotWait {
				t.Errorf("the refusal took %s, want %s", took, f.srv.avatarSlotWait)
			}
			busy(t, f, rec, 1)
		})
	})
	t.Run("the client goes while it waits", func(t *testing.T) {
		slots, wait, render := f.srv.avatarSlots, f.srv.avatarSlotWait, f.srv.renderAvatar
		t.Cleanup(func() {
			f.srv.avatarSlots, f.srv.avatarSlotWait, f.srv.renderAvatar = slots, wait, render
		})
		f.srv.avatarSlotWait = time.Hour
		for _, phase := range []string{"before counting the attempt", "before acquiring", "during the wait", "just after acquiring"} {
			t.Run(phase, func(t *testing.T) {
				logs := captureLogsLocked(t)
				synctest.Test(t, func(t *testing.T) {
					// Create the slot in the bubble so synctest can see a blocked wait.
					f.srv.avatarSlots = make(chan struct{}, avatarDecodeSlots)
					f.srv.renderAvatar = func(context.Context, avatar.Source) (avatar.Rendition, error) {
						t.Error("a cancelled slot wait reached the decoder")
						return avatar.Rendition{}, context.Canceled
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					var body io.Reader = bytes.NewReader(picture(t, 1))
					wantRows := refusedRows(t, f, store.AvatarRefusedBusy) + 1
					switch phase {
					case "before counting the attempt":
						// The handler reads its clock after auth, just before the transaction.
						now := f.srv.now
						defer func() { f.srv.now = now }()
						f.srv.now = func() time.Time {
							cancel()
							return now()
						}
						wantRows--
					case "before acquiring":
						body = &goneAtEOF{r: body, cancel: cancel}
					case "during the wait":
						f.srv.avatarSlots <- struct{}{}
					case "just after acquiring":
						ctx = cancelOnAvatarSlot{Context: ctx, slots: f.srv.avatarSlots, cancel: cancel}
					}
					wantHeld := len(f.srv.avatarSlots)
					req := httptest.NewRequest(http.MethodPut, avatarPath(f.alice.ID), body).WithContext(ctx)
					req.Header.Set("Authorization", "Bearer "+f.aliceTok)
					rec := httptest.NewRecorder()
					if phase == "during the wait" {
						done := make(chan struct{})
						go func() {
							defer close(done)
							f.srv.Handler().ServeHTTP(rec, req)
						}()
						synctest.Wait()
						select {
						case <-done:
							t.Fatal("the upload did not wait for the held slot")
						default:
						}
						cancel()
						<-done
					} else {
						f.srv.Handler().ServeHTTP(rec, req)
					}
					busy(t, f, rec, wantRows)
					if n := len(f.srv.avatarSlots); n != wantHeld {
						t.Errorf("%d slots held after cancellation, want %d", n, wantHeld)
					}
					if got := logs.String(); strings.Contains(got, "level=ERROR") {
						t.Errorf("cancelling the request logged an error: %s", got)
					}
				})
			})
		}
	})
	t.Run("a refused body does not wait for the slot", func(t *testing.T) {
		f.srv.avatarSlotWait = time.Hour
		defer func() { f.srv.avatarSlotWait = 100 * time.Millisecond }()
		for _, body := range [][]byte{avatartest.SVG(), avatartest.ScanBomb(4000, 3000, 40), avatartest.PNGHeaderOf(4000, 3000, 16, 6, 0)} {
			assertErrorBody(t, putAvatar(t, f.srv, f.aliceTok, f.alice.ID, body), http.StatusBadRequest, schema.ErrorCodeAvatarInvalid)
		}
	})
	// The slot is as it was, and freeing it lets the next through.
	if len(f.srv.avatarSlots) != 1 {
		t.Fatalf("%d slots taken after the refusals, want the 1 held", len(f.srv.avatarSlots))
	}
	<-f.srv.avatarSlots
	setAvatar(t, f.srv, f.aliceTok, f.alice.ID, 1)
	if len(f.srv.avatarSlots) != 0 {
		t.Errorf("an upload kept its slot: %d taken", len(f.srv.avatarSlots))
	}
}

// cancelOnAvatarSlot cancels at the first context check made with a slot
// held by this request. The test starts with an empty semaphore.
type cancelOnAvatarSlot struct {
	context.Context
	slots  chan struct{}
	cancel context.CancelFunc
}

func (c cancelOnAvatarSlot) Err() error {
	if len(c.slots) > 0 {
		c.cancel()
	}
	return c.Context.Err()
}

// The slot comes back however the decode ends: a panic in it included.
func TestAvatarSlotReleasedOnPanic(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	f.srv.renderAvatar = func(context.Context, avatar.Source) (avatar.Rendition, error) { panic("a decoder bug") }
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		putAvatar(t, f.srv, f.aliceTok, f.alice.ID, picture(t, 1))
	}()
	if n := len(f.srv.avatarSlots); n != 0 {
		t.Fatalf("%d slots taken after a panicking decode", n)
	}
	f.srv.renderAvatar = avatar.Render
	setAvatar(t, f.srv, f.aliceTok, f.alice.ID, 1)
}

// A decode that runs out of time is avatar_invalid, audited timeout; one
// whose client went is audited interrupted. Each was counted as an attempt.
func TestAvatarRenderStopped(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		status int
		code   string
		reason string
	}{
		{"out of time", avatar.ErrTimeout, http.StatusBadRequest, schema.ErrorCodeAvatarInvalid, store.AvatarRefusedTimeout},
		{"the client went", context.Canceled, http.StatusBadRequest, "upload_interrupted", store.AvatarRefusedInterrupted},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			f.srv.renderAvatar = func(context.Context, avatar.Source) (avatar.Rendition, error) { return avatar.Rendition{}, c.err }
			assertErrorBody(t, putAvatar(t, f.srv, f.aliceTok, f.alice.ID, picture(t, 1)), c.status, c.code)
			if n := refusedRows(t, f, c.reason); n != 1 {
				t.Errorf("%d %s rows, want 1", n, c.reason)
			}
			if n := countAction(f.audit(t), store.AuditAvatarSetAttempted); n != 1 {
				t.Errorf("%d attempt rows, want 1", n)
			}
		})
	}
}

// stopsAt is the end of a body that fails with err once r is read.
type stopsAt struct {
	r   io.Reader
	err error
}

func (b *stopsAt) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		return n, b.err
	}
	return n, err
}

// goneAtEOF cancels its request once its body has been read: the client
// that leaves before its picture can take a decode slot.
type goneAtEOF struct {
	r      io.Reader
	cancel context.CancelFunc
}

func (b *goneAtEOF) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		b.cancel()
	}
	return n, err
}

// The security review's four measurements: each way of making the server
// read or decode without it counting now counts, and none gets past the
// attempt limit.
func TestAvatarEveryAttemptCounts(t *testing.T) {
	attempts := func(t *testing.T, f *authFixture) int {
		return countAction(f.audit(t), store.AuditAvatarSetAttempted)
	}
	statuses := func(codes map[int]int, want map[int]int) error {
		if !maps.Equal(codes, want) {
			return fmt.Errorf("statuses %v, want %v", codes, want)
		}
		return nil
	}
	tests := []struct {
		name string
		run  func(t *testing.T, f *authFixture) map[int]int
		want map[int]int
		// rows is the refusal rows wanted, by reason.
		rows map[string]int
	}{
		{"the same picture, 100 times", func(t *testing.T, f *authFixture) map[int]int {
			codes := map[int]int{}
			pic := picture(t, 1)
			for range 100 {
				codes[putAvatar(t, f.srv, f.aliceTok, f.alice.ID, pic).Code]++
			}
			return codes
		}, map[int]int{200: avatarAttemptsPerDay, 429: 100 - avatarAttemptsPerDay}, nil},
		{"100 bodies that stop arriving", func(t *testing.T, f *authFixture) map[int]int {
			codes := map[int]int{}
			pic := picture(t, 1)
			for range 100 {
				body := &stopsAt{r: bytes.NewReader(pic[:len(pic)/2]), err: errors.New("i/o timeout")}
				codes[avatarRequest(t, f.srv, http.MethodPut, avatarPath(f.alice.ID), f.aliceTok, body, nil).Code]++
			}
			return codes
		}, map[int]int{400: avatarAttemptsPerDay, 429: 100 - avatarAttemptsPerDay}, map[string]int{"interrupted": avatarAttemptsPerDay}},
		{"60 pictures whose client goes after the body", func(t *testing.T, f *authFixture) map[int]int {
			codes := map[int]int{}
			for i := range 60 {
				ctx, cancel := context.WithCancel(context.Background())
				req := httptest.NewRequest(http.MethodPut, avatarPath(f.alice.ID), &goneAtEOF{r: bytes.NewReader(picture(t, i)), cancel: cancel}).WithContext(ctx)
				req.Header.Set("Authorization", "Bearer "+f.aliceTok)
				rec := httptest.NewRecorder()
				f.srv.Handler().ServeHTTP(rec, req)
				codes[rec.Code]++
				cancel()
			}
			return codes
		}, map[int]int{503: avatarAttemptsPerDay, 429: 60 - avatarAttemptsPerDay}, map[string]int{"busy": avatarAttemptsPerDay}},
		{"200 invalid uploads at once", func(t *testing.T, f *authFixture) map[int]int {
			var wg sync.WaitGroup
			var mu sync.Mutex
			codes := map[int]int{}
			for range 200 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					rec := putAvatar(t, f.srv, f.aliceTok, f.alice.ID, avatartest.SVG())
					mu.Lock()
					codes[rec.Code]++
					mu.Unlock()
				}()
			}
			wg.Wait()
			return codes
		}, map[int]int{400: avatarAttemptsPerDay, 429: 200 - avatarAttemptsPerDay}, map[string]int{"invalid": avatarAttemptsPerDay}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			codes := tt.run(t, f)
			if tt.want != nil {
				if err := statuses(codes, tt.want); err != nil {
					t.Error(err)
				}
			}
			if n := attempts(t, f); n != avatarAttemptsPerDay {
				t.Errorf("%d attempt rows, want the limit, %d (statuses %v)", n, avatarAttemptsPerDay, codes)
			}
			if n := countAction(f.audit(t), store.AuditAvatarSet); n > avatarSetsPerDay {
				t.Errorf("%d avatar_set rows, over the limit of %d", n, avatarSetsPerDay)
			}
			for reason, want := range tt.rows {
				if n := refusedRows(t, f, reason); n != want {
					t.Errorf("%d %s rows, want %d", n, reason, want)
				}
			}
			// Whatever the clients did, the next upload is refused.
			assertLimited(t, putAvatar(t, f.srv, f.aliceTok, f.alice.ID, picture(t, 99)))
		})
	}
}

// checkAvatarChunks is the chunk rule of avatars.md §3.3: IHDR [PLTE]
// [tRNS] IDAT+ IEND.
func checkAvatarChunks(types []string) error {
	i := 0
	take := func(want string) bool {
		if i < len(types) && types[i] == want {
			i++
			return true
		}
		return false
	}
	ok := take("IHDR")
	take("PLTE")
	take("tRNS")
	ok = ok && take("IDAT")
	for take("IDAT") {
	}
	if !ok || !take("IEND") || i != len(types) {
		return fmt.Errorf("the stored PNG's chunks are %v, want IHDR [PLTE] [tRNS] IDAT* IEND", types)
	}
	return nil
}

// decodedPNG decodes a stored PNG to NRGBA.
func decodedPNG(t *testing.T, p []byte) *image.NRGBA {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(p))
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out
}

func pixelAt(t *testing.T, p []byte, x, y int) color.NRGBA {
	t.Helper()
	return decodedPNG(t, p).NRGBAAt(x, y)
}

// allNear reports whether every pixel of a stored PNG is within 3 of c.
func allNear(t *testing.T, p []byte, c color.NRGBA) bool {
	t.Helper()
	img := decodedPNG(t, p)
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			if !colorNear(img.NRGBAAt(x, y), c, 3) {
				return false
			}
		}
	}
	return true
}

func colorNear(a, b color.NRGBA, tol int) bool {
	d := func(x, y uint8) bool { return int(x)-int(y) <= tol && int(y)-int(x) <= tol }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B) && d(a.A, b.A)
}
