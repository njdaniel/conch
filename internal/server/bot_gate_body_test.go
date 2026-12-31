package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3691: a request to a gate input route opens the bot gate generation
// only once its body has arrived and ends it before it answers, so no bot
// waits for a client. The tests that no frame is sent on an old decision are
// in bot_ws_test.go.

// gateStable reports whether no change is in flight.
func gateStable(srv *Server) bool { return srv.bots.snapshot().stable }

// While a request to a gate input route is still arriving, a bot gets its
// frame and may ask for context.
func TestBotStreamRunsWhileARequestArrives(t *testing.T) {
	for _, tt := range []struct {
		name, method string
		// path names the target; msg is a message of alice's.
		path func(w *botWorld, msg int64) string
		tok  func(w *botWorld) string
		body func(t *testing.T, w *botWorld) string
		want int
	}{
		{"always", "PUT",
			func(w *botWorld, _ int64) string { return fmt.Sprintf("/v1/principals/%d/manifest", w.helper.ID) },
			func(w *botWorld) string { return w.rootTok },
			func(t *testing.T, w *botWorld) string { return inviteJSON(t, botTestManifest(w.general.ID)) },
			http.StatusOK},
		{"with bots", "PUT",
			func(_ *botWorld, msg int64) string {
				return fmt.Sprintf("/v2/channels/general/messages/%d/body", msg)
			},
			func(w *botWorld) string { return w.aliceTok },
			func(*testing.T, *botWorld) string { return `{"body":"edited"}` },
			http.StatusOK},
		{"a body the route does not read", "DELETE",
			func(_ *botWorld, msg int64) string {
				return fmt.Sprintf("/v2/channels/general/messages/%d/own", msg)
			},
			func(w *botWorld) string { return w.aliceTok },
			func(*testing.T, *botWorld) string { return `{"unused":true}` },
			http.StatusNoContent},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newBotWorld(t)
			ws := wsTestServer(t, w.srv)
			base := "http" + strings.TrimPrefix(ws, "ws")
			target := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "not for a bot"})
			frames := w.botSocket(t, ws)

			h := mustHold(t, base, tt.method, tt.path(w, target.ID), tt.tok(w), tt.body(t, w))
			trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper are you there?"})
			if got := frameIDs(collect(frames, 50*time.Millisecond, trigger.ID)); got[trigger.ID] != 1 {
				t.Errorf("frames %v: the trigger %d waited for another client's request", got, trigger.ID)
			}
			if rec := w.context(t, trigger.ID, fmt.Sprintf("revision=%d", w.rev)); rec.Code != http.StatusOK {
				t.Errorf("context while a request arrives = %d %s", rec.Code, rec.Body)
			}
			stamp := w.srv.bots.snapshot()
			if status, _, body := h.finish(t); status != tt.want {
				t.Errorf("the held request = %d %s, want %d", status, body, tt.want)
			}
			if w.srv.bots.current(stamp) {
				t.Error("the request changed an input of the gate and left the generation where it was")
			}
		})
	}
}

// While a client has yet to read the answer to its request, a bot gets the
// frame another member's message asks for, and the client still gets the whole
// answer when it reads on.
func TestBotStreamRunsWhileAnAnswerWaits(t *testing.T) {
	w := newBotWorld(t)
	w.srv.botSweepInterval = 50 * time.Millisecond
	ws := wsTestServer(t, w.srv)
	target := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "not for a bot"})
	frames := w.botSocket(t, ws)
	db := heldTestDB(t, w.srv)
	// Each "<" is six bytes in the answer, so that it is larger than what the
	// socket buffers hold for a client that does not read.
	text := strings.Repeat("<", 1<<20-100)
	body := `{"body":"` + text + `"}`

	conn, br, addr := dialRaw(t, "http"+strings.TrimPrefix(ws, "ws"))
	if _, err := fmt.Fprintf(conn, "PUT /v2/channels/general/messages/%d/body HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s",
		target.ID, addr, w.aliceTok, len(body), body); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the edit", func() bool {
		return countRows(t, db, "SELECT COUNT(*) FROM messages WHERE id = ? AND length(body) = ?", target.ID, len(text)) == 1
	})
	trigger := w.post(t, w.carolTok, schema.PostMessageRequestV2{Body: "@helper are you there?"})
	if got := frameIDs(collect(frames, 50*time.Millisecond, trigger.ID)); got[trigger.ID] != 1 {
		t.Errorf("frames %v: the trigger %d waited for another client to read its answer", got, trigger.ID)
	}

	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out schema.EditMessageResponseV1
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || out.Message.ID != target.ID || out.Message.Body != text {
		t.Errorf("the answer = %d, message %d of %d bytes, want the edited message whole", resp.StatusCode, out.Message.ID, len(out.Message.Body))
	}
}

// The collected answer reaches the client with its status and headers: the
// handler's own, and the ones set around it.
func TestBotGateAnswerHeaders(t *testing.T) {
	w := newBotWorld(t)
	credID, _ := heldCredential(t, w.srv.store, w.carol.ID)
	msg := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "short-lived"})
	base := heldServer(t, w.srv)
	for _, tt := range []struct {
		name, method, path, tok string
		body                    int // bytes sent
		status                  int
		header, want            string
		closes                  bool
	}{
		{"a secret is not cached", "POST", fmt.Sprintf("/v1/credentials/%d/rotate", credID), w.rootTok, 0,
			http.StatusCreated, "Cache-Control", "no-store", false},
		{"a refusal", "PUT", "/v1/principals/1/role", w.rootTok, 2,
			http.StatusBadRequest, "Content-Type", "application/json", false},
		{"no body wanted and too much sent", "DELETE", fmt.Sprintf("/v2/channels/general/messages/%d/own", msg.ID), w.aliceTok, botGateUnusedBodyBytes + 2,
			http.StatusNoContent, "Content-Type", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(tt.method, base+tt.path, strings.NewReader(strings.Repeat(" ", tt.body)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+tt.tok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tt.status {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.status)
			}
			if got := resp.Header.Get(tt.header); got != tt.want {
				t.Errorf("%s = %q, want %q", tt.header, got, tt.want)
			}
			if resp.Header.Get(schema.RequestIDHeader) == "" {
				t.Error("no request id")
			}
			if resp.Close != tt.closes {
				t.Errorf("connection closes = %t, want %t", resp.Close, tt.closes)
			}
		})
	}
}

// A handler that panics ends the generation, writes nothing and is not
// recovered here.
func TestBotGatePanicEndsGeneration(t *testing.T) {
	const boom = "the handler's panic"
	f := newBotFixture(t)
	h := f.srv.botGateInputStep(botInputAlways, route{
		pattern: "PUT /v1/principals/{id}/role",
		handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			panic(boom)
		}),
	})
	answer := &watchedAnswer{ResponseRecorder: httptest.NewRecorder(), srv: f.srv}
	stamp := f.srv.bots.snapshot()
	func() {
		defer func() {
			if v := recover(); v != boom {
				t.Errorf("recovered %v, want the handler's own panic", v)
			}
		}()
		h.ServeHTTP(answer, httptest.NewRequest("PUT", "/", strings.NewReader("{}")))
	}()
	if answer.answered {
		t.Error("something was written")
	}
	if !gateStable(f.srv) || f.srv.bots.current(stamp) {
		t.Error("the generation is still open, or never moved")
	}
}

// arrivingBody is a request body that notes what the gate did while it was
// read.
type arrivingBody struct {
	srv      *Server
	r        io.Reader
	sawEnd   bool
	inFlight bool
}

func (b *arrivingBody) Read(p []byte) (int, error) {
	if !gateStable(b.srv) {
		b.inFlight = true
	}
	n, err := b.r.Read(p)
	b.sawEnd = b.sawEnd || err == io.EOF
	return n, err
}

// watchedAnswer is a response writer that notes what the gate did while it was
// written to.
type watchedAnswer struct {
	*httptest.ResponseRecorder
	srv      *Server
	answered bool
	inFlight bool
}

func (w *watchedAnswer) note() {
	w.answered = true
	if !gateStable(w.srv) {
		w.inFlight = true
	}
}

func (w *watchedAnswer) WriteHeader(code int) {
	w.note()
	w.ResponseRecorder.WriteHeader(code)
}

func (w *watchedAnswer) Write(b []byte) (int, error) {
	w.note()
	return w.ResponseRecorder.Write(b)
}

// No listed route reads its body or writes its answer inside the generation,
// and each reads the body to the end first, whether its handler wants one or
// not. A route added to the list is held to the same.
func TestBotGateWaitsForNoClient(t *testing.T) {
	f := newBotFixture(t)
	f.profile(t, true)
	for pattern := range botGateInputRoutes {
		t.Run(pattern, func(t *testing.T) {
			exp, ok := routeExpectations[pattern]
			if !ok {
				t.Fatal("no routeExpectations entry")
			}
			body := exp.body
			if body == "" {
				body = "{}"
			}
			b := &arrivingBody{srv: f.srv, r: strings.NewReader(body)}
			req := httptest.NewRequest(routeMethod(pattern), exp.path, b)
			req.Header.Set("Authorization", "Bearer "+f.rootTok)
			stamp := f.srv.bots.snapshot()
			answer := &watchedAnswer{ResponseRecorder: httptest.NewRecorder(), srv: f.srv}
			f.srv.Handler().ServeHTTP(answer, req)
			if !answer.answered {
				t.Error("no answer")
			}
			if answer.inFlight {
				t.Error("the answer was written while the generation was open")
			}
			if b.inFlight {
				t.Error("the body was read while the generation was open")
			}
			if !b.sawEnd {
				t.Error("the body was not read to its end")
			}
			if f.srv.bots.current(stamp) {
				t.Error("the generation did not move")
			}
			if !gateStable(f.srv) {
				t.Error("the generation is still open after the answer")
			}
		})
	}
}

// Each route takes a body of its own limit and refuses a longer one with its
// own answer. The limits and answers here are the handlers', written out, so
// that botGateBodyLimit cannot drift from them.
func TestBotGateBodyLimits(t *testing.T) {
	const tooLarge, invalid = "request_too_large", "invalid_request"
	f := newBotFixture(t)
	f.profile(t, true)
	msg, err := f.srv.store.InsertMessageV1(context.Background(), f.general.ID, f.root.ID, "mine", nil, store.PostingAuthenticated)
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		path  string // the routeExpectations path when empty
		limit int
		// The answer to a body over the limit.
		status int
		code   string
	}{
		"PUT /v1/channels/{id}/settings":                        {"", 1 << 20, 413, tooLarge},
		"PUT /v1/principals/{id}/manifest":                      {"", 1 << 20, 413, tooLarge},
		"PUT /v1/principals/{id}/name":                          {"", 1 << 20, 413, tooLarge},
		"PUT /v2/channels/{channel}/messages/{message_id}/body": {fmt.Sprintf("/v2/channels/general/messages/%d/body", msg.ID), 1 << 20, 413, tooLarge},
		"POST /v1/principals/hide":                              {"", 4 << 10, 413, tooLarge},
		"PUT /v1/principals/{id}/sponsor":                       {"", 4 << 10, 413, tooLarge},
		"PUT /v1/principals/{id}/role":                          {"", 4 << 10, 413, tooLarge},
		"POST /v1/invites/{id}/disable-joiners":                 {"", 4 << 10, 413, tooLarge},
		"POST /v1/principals/{id}/disable-invitees":             {"", 4 << 10, 413, tooLarge},
		"POST /v1/principals/{id}/credentials/revoke-all":       {fmt.Sprintf("/v1/principals/%d/credentials/revoke-all", f.root.ID), 8 << 10, 400, invalid},
	}
	// The routes whose handler reads no body. A route added to the gate's
	// list goes here or in tests: with no limit its body is thrown away.
	noBody := map[string]bool{
		"DELETE /v1/channels/{channel}/members/{principal_id}":    true,
		"PUT /v1/channels/{channel}/bans/{principal_id}":          true,
		"POST /v1/principals/{id}/disable":                        true,
		"POST /v1/principals/{id}/hide":                           true,
		"DELETE /v1/credentials/{credential_id}":                  true,
		"DELETE /v1/credentials/current":                          true,
		"DELETE /v1/credentials/mine/{id}":                        true,
		"POST /v1/credentials/{credential_id}/rotate":             true,
		"POST /v1/principals/{id}/issued/revoke-all":              true,
		"DELETE /v2/channels/{channel}/messages/{message_id}":     true,
		"DELETE /v2/channels/{channel}/messages/{message_id}/own": true,
		"POST /v1/channels/{channel}/leave":                       true,
		"POST /v1/agents/scope-requests/{id}/apply":               true,
	}
	for pattern := range botGateInputRoutes {
		tt, reads := tests[pattern]
		if reads == noBody[pattern] {
			t.Errorf("%s: say in this test whether its handler reads a body, once, and give botGateBodyLimit its limit if it does", pattern)
		}
		if got, want := botGateBodyLimit(pattern), int64(tt.limit); got != want {
			t.Errorf("%s: limit = %d, want %d", pattern, got, want)
		}
	}
	for pattern, tt := range tests {
		t.Run(pattern, func(t *testing.T) {
			path := tt.path
			if path == "" {
				path = routeExpectations[pattern].path
			}
			// A field no route has: the body is read to its end and refused,
			// so nothing changes.
			pad := func(size int) string {
				b := `{"nonesuch":1}`
				return strings.Repeat(" ", size-len(b)) + b
			}
			at := f.do(t, routeMethod(pattern), path, f.rootTok, pad(tt.limit))
			assertErrorBody(t, at, http.StatusBadRequest, invalid)
			over := f.do(t, routeMethod(pattern), path, f.rootTok, pad(tt.limit+1))
			assertErrorBody(t, over, tt.status, tt.code)
			if at.Body.String() == over.Body.String() {
				t.Errorf("a body over the limit got the answer of a malformed one: %s", over.Body)
			}
		})
	}
	t.Run("the order of checks", func(t *testing.T) {
		// A channel that does not exist is answered before the body is
		// judged, as ever.
		rec := f.do(t, "PUT", "/v2/channels/nonesuch/messages/1/body", f.rootTok, strings.Repeat(" ", 1<<20+1))
		if rec.Code != http.StatusNotFound {
			t.Errorf("= %d %s, want 404", rec.Code, rec.Body)
		}
	})
}

// A body that does not arrive in time is refused, changes nothing, and never
// held a bot up.
func TestBotGateBodyTooSlow(t *testing.T) {
	const limit = 200 * time.Millisecond
	for _, tt := range []struct {
		name, method, path, body string
		root                     bool
	}{
		{"always", "PUT", "/v1/principals/{bot}/manifest", `{"display_name":"x"}`, true},
		{"with bots", "PUT", "/v2/channels/general/messages/{msg}/body", `{"body":"edited"}`, false},
		{"a body the route does not read", "DELETE", "/v2/channels/general/messages/{msg}/own", `{"unused":true}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newBotWorld(t)
			w.srv.botGateBodyTimeout = limit
			base := heldServer(t, w.srv)
			target := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "as it was"})
			tok := w.aliceTok
			if tt.root {
				tok = w.rootTok
			}
			before := storedRows(t, heldTestDB(t, w.srv))
			stamp := w.srv.bots.snapshot()
			start := time.Now()
			path := strings.NewReplacer("{msg}", fmt.Sprint(target.ID), "{bot}", fmt.Sprint(w.helper.ID)).Replace(tt.path)
			h := mustHold(t, base, tt.method, path, tok, tt.body)
			h.rest = ""
			status, _, body := h.finish(t)
			if status != http.StatusBadRequest || !strings.Contains(body, `"invalid_request"`) || !strings.Contains(body, "could not be read") {
				t.Errorf("= %d %s, want a 400 for a body that could not be read", status, body)
			}
			// The rest of the body may still come, so the connection cannot
			// carry another request.
			if _, err := h.br.ReadByte(); err != io.EOF {
				t.Errorf("after the answer the connection gave %v, want it closed", err)
			}
			if took := time.Since(start); took < limit {
				t.Errorf("refused after %v, before the limit", took)
			}
			if !w.srv.bots.current(stamp) {
				t.Error("a request that never arrived moved the generation")
			}
			for _, row := range changedRows(before, storedRows(t, heldTestDB(t, w.srv))) {
				t.Errorf("a request that never arrived changed what is stored: %s", row)
			}
		})
	}
}

// A body over the size limit whose rest never comes gets its 413 within the
// time limit too: net/http reads on before it answers, on the same clock.
func TestBotGateBodyOverLimitThenStalls(t *testing.T) {
	w := newBotWorld(t)
	w.srv.botGateBodyTimeout = 200 * time.Millisecond
	conn, br, addr := dialRaw(t, heldServer(t, w.srv))
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(conn, "PUT /v1/principals/1/role HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s",
		addr, w.rootTok, 100<<10, strings.Repeat(" ", 5<<10)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("= %d, want 413", resp.StatusCode)
	}
}

// dialRaw opens a connection to base for a test that writes its requests
// itself.
func dialRaw(t *testing.T, base string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	addr := strings.TrimPrefix(base, "http://")
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	return conn, bufio.NewReader(conn), addr
}

// The time limit is the body's alone: a handler that runs past it is not cut
// short, and the connection serves later requests.
func TestBotGateBodyDeadlineEnds(t *testing.T) {
	const limit = 150 * time.Millisecond
	w := newBotWorld(t)
	w.srv.botGateBodyTimeout = limit
	slow := make(chan error, 1)
	mux := http.NewServeMux()
	mux.Handle("PUT /slow", w.srv.botGateInputStep(botInputAlways, route{
		pattern: "PUT /v1/principals/{id}/role",
		handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(3 * limit):
			}
			slow <- r.Context().Err()
			rw.WriteHeader(http.StatusNoContent)
		}),
	}))
	mux.Handle("/", w.srv.Handler())
	web := httptest.NewServer(mux)
	t.Cleanup(web.Close)
	conn, br, addr := dialRaw(t, web.URL)
	for _, tt := range []struct {
		name, path, body string
		want             int
	}{
		{"a handler slower than the limit", "/slow", `{}`, http.StatusNoContent},
		{"after it", "/v1/principals/1/role", `{}`, http.StatusBadRequest},
		{"over the size limit", "/v1/principals/1/role", strings.Repeat(" ", 5<<10), http.StatusRequestEntityTooLarge},
		{"after that", "/v1/principals/1/role", `{}`, http.StatusBadRequest},
	} {
		if _, err := fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s",
			tt.path, addr, w.rootTok, len(tt.body), tt.body); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tt.want || resp.Close {
			t.Errorf("%s: %d (close %t), want %d on a connection that stays open", tt.name, resp.StatusCode, resp.Close, tt.want)
		}
		// Longer than the limit between two requests.
		time.Sleep(2 * limit)
	}
	if err := <-slow; err != nil {
		t.Errorf("the slow handler's request was cancelled: %v", err)
	}
}

// Whether bots exist is asked when the body has arrived: a profile attached
// meanwhile makes the request a change.
func TestBotGateProfileAttachedWhileBodyArrives(t *testing.T) {
	f := newBotFixture(t)
	open := false
	h := f.srv.botGateInputStep(botInputWithBots, route{
		pattern: "PUT /v1/principals/{id}/name",
		handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { open = !gateStable(f.srv) }),
	})
	attach := readerFunc(func([]byte) (int, error) {
		f.profile(t, true)
		return 0, io.EOF
	})
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", attach))
	if !open {
		t.Error("the handler ran outside the generation with a bot on the server")
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A request the class check refuses changes nothing: its body is not read and
// the generation does not move.
func TestBotGateRefusedByClass(t *testing.T) {
	w := newBotWorld(t)
	for _, tt := range []struct{ name, pattern string }{
		{"permission", "PUT /v1/principals/{id}/manifest"},
		{"owner", "PUT /v1/principals/{id}/role"},
		{"channel manager", "DELETE /v1/channels/{channel}/members/{principal_id}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := &arrivingBody{srv: w.srv, r: strings.NewReader("{}")}
			req := httptest.NewRequest(routeMethod(tt.pattern), routeExpectations[tt.pattern].path, b)
			req.Header.Set("Authorization", "Bearer "+w.carolTok)
			rec := httptest.NewRecorder()
			stamp := w.srv.bots.snapshot()
			w.srv.Handler().ServeHTTP(rec, req)
			assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
			if b.sawEnd {
				t.Error("the body was read")
			}
			if !w.srv.bots.current(stamp) {
				t.Error("a refused request moved the generation")
			}
		})
	}
}
